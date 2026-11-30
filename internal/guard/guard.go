// Package guard decides which requests the automated browser may make.
//
// The worker holds a session with full rights on the Amazon account, so the
// browser is restricted to the pages it needs. Anything that could buy,
// delete or deregister is refused outright.
package guard

import (
	"net/url"
	"regexp"
	"strings"
)

// Decision is the result of checking one request.
type Decision int

const (
	Allow Decision = iota
	Block
)

func (d Decision) String() string {
	if d == Allow {
		return "allow"
	}
	return "block"
}

// Policy holds the rules for one browser session.
type Policy struct {
	// ReadOnly blocks state-changing methods sent to the parent dashboard,
	// except POSTs to endpoints whose names say they only read data.
	// Sign-in still works, because sign-in lives on www.amazon.co.jp.
	ReadOnly bool
	// AllowAccountWrites lets state-changing requests reach Amazon hosts
	// other than the parent dashboard. Only signing in needs it; syncing
	// and applying never write anywhere but the dashboard, so for them a
	// request that would (an account setting, a purchase flow under a path
	// deniedPath does not know) is refused.
	AllowAccountWrites bool
}

// navigationHosts are the hosts the browser may navigate to as a page.
// Subresources (images, scripts, telemetry) are not limited by host, so
// pages load the same way they do for a person.
var navigationHosts = []string{
	"parents.amazon.co.jp",
	"www.amazon.co.jp",
	"amazon.co.jp",
}

var parentHosts = []string{
	"parents.amazon.co.jp",
}

// deniedPath matches paths that must never be requested on an Amazon host.
var deniedPath = regexp.MustCompile(`(?i)(^|/)(gp/buy|gp/cart|cart|checkout|gp/checkoutportal|gp/aw/c|gp/digital/fiona/.*(delete|deregister)|hz/mycd/.*(delete|deregister|return))(/|$|\?)`)

// readOnlyPost matches dashboard endpoints that use POST only to fetch data
// (for example /ajax/get-explore-page-data). In read-only mode these pass;
// every other state-changing request to the dashboard is blocked and logged,
// which also reveals the names of the write endpoints.
var readOnlyPost = regexp.MustCompile(`(?i)^/ajax/(get|fetch|list|search|load|query)[-_]`)

var mutatingMethods = map[string]bool{
	"POST":   true,
	"PUT":    true,
	"PATCH":  true,
	"DELETE": true,
}

// Check decides whether a request may go out.
func (p Policy) Check(rawURL, method string, isNavigation bool) (Decision, string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return Block, "unparsable url"
	}
	if u.Scheme == "data" || u.Scheme == "blob" {
		return Allow, ""
	}
	host := strings.ToLower(u.Hostname())

	if isAmazonHost(host) && deniedPath.MatchString(u.Path) {
		return Block, "denied path"
	}
	if isNavigation && !hostIn(host, navigationHosts) {
		return Block, "navigation outside allowlist"
	}
	mutating := mutatingMethods[strings.ToUpper(method)]
	if p.ReadOnly && mutating && hostIn(host, parentHosts) && !readOnlyPost.MatchString(u.Path) {
		return Block, "read-only mode"
	}
	if !p.AllowAccountWrites && mutating && isAmazonHost(host) && !hostIn(host, parentHosts) {
		return Block, "write outside the dashboard"
	}
	return Allow, ""
}

func isAmazonHost(host string) bool {
	return host == "amazon.co.jp" || strings.HasSuffix(host, ".amazon.co.jp")
}

func hostIn(host string, list []string) bool {
	for _, h := range list {
		if host == h {
			return true
		}
	}
	return false
}
