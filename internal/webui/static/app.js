// Forms with data-confirm ask before they are sent. (No inline handlers:
// the Content-Security-Policy allows only this site's own scripts.)
document.addEventListener("submit", function (e) {
  var msg = e.target.getAttribute && e.target.getAttribute("data-confirm");
  if (msg && !window.confirm(msg)) {
    e.preventDefault();
  }
});
