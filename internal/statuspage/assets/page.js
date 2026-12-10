// Plumb status page: theme switch, 30/90 days, day detail and a quiet
// refresh. The page works without it; this only adds comfort.
(function () {
  "use strict";
  var root = document.documentElement;
  var store = {
    get: function (k) { try { return localStorage.getItem(k); } catch (e) { return null; } },
    set: function (k, v) { try { localStorage.setItem(k, v); } catch (e) {} }
  };

  function applyTheme(t) {
    if (t === "light" || t === "dark") root.setAttribute("data-theme", t); else root.removeAttribute("data-theme");
    document.querySelectorAll("[data-theme-set]").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b.getAttribute("data-theme-set") === (t || "auto")));
    });
  }
  applyTheme(store.get("plumb-theme"));

  document.addEventListener("DOMContentLoaded", function () {
    var main = document.querySelector("main");

    var themes = document.querySelector("[data-theme-switch]");
    if (themes) {
      themes.hidden = false;
      applyTheme(store.get("plumb-theme"));
      themes.addEventListener("click", function (e) {
        var t = e.target.getAttribute("data-theme-set");
        if (!t) return;
        store.set("plumb-theme", t);
        applyTheme(t);
      });
    }

    function setRange(r) {
      main.classList.toggle("r30", r === "30");
      main.classList.toggle("r90", r !== "30");
      document.querySelectorAll("[data-range]").forEach(function (b) {
        b.setAttribute("aria-pressed", String(b.getAttribute("data-range") === r));
      });
    }
    var ranges = document.querySelector("[data-range-switch]");
    if (ranges) {
      ranges.hidden = false;
      setRange(store.get("plumb-range") || "90");
      ranges.addEventListener("click", function (e) {
        e.preventDefault(); // it sits inside the group's <summary>
        var r = e.target.getAttribute("data-range");
        if (!r) return;
        store.set("plumb-range", r);
        setRange(r);
      });
    }

    function setView(v) {
      main.classList.toggle("list", v === "list");
      document.querySelectorAll("[data-view]").forEach(function (b) {
        b.setAttribute("aria-pressed", String(b.getAttribute("data-view") === v));
      });
    }
    var views = document.querySelector("[data-view-switch]");
    if (views) {
      views.hidden = false;
      setView(store.get("plumb-view") || "cards");
      views.addEventListener("click", function (e) {
        e.preventDefault();
        var v = e.target.getAttribute("data-view");
        if (!v) return;
        store.set("plumb-view", v);
        setView(v);
      });
    }

    // Day detail: one open at a time per row; arrow keys move along the bars.
    document.querySelectorAll(".bars").forEach(function (bars) {
      var buttons = bars.querySelectorAll("button");
      if (buttons.length) buttons[buttons.length - 1].tabIndex = 0;
      var detail = bars.closest(".card").querySelector(".day");
      function show(b) {
        var open = b.getAttribute("aria-expanded") === "true";
        buttons.forEach(function (x) { x.setAttribute("aria-expanded", "false"); });
        if (open) { detail.hidden = true; return; }
        b.setAttribute("aria-expanded", "true");
        detail.textContent = "";
        var head = document.createElement("b");
        var avail = b.getAttribute("data-avail");
        head.textContent = b.getAttribute("data-day") + " · " + (avail === "no data" ? avail : avail + " available");
        detail.appendChild(head);
        detail.appendChild(document.createTextNode("\n" + (b.getAttribute("data-notes") || "No problems recorded")));
        detail.hidden = false;
      }
      bars.addEventListener("click", function (e) {
        if (e.target.tagName === "BUTTON") show(e.target);
      });
      bars.addEventListener("keydown", function (e) {
        if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
        var list = Array.prototype.filter.call(buttons, function (x) { return x.offsetParent !== null; });
        var i = list.indexOf(document.activeElement) + (e.key === "ArrowLeft" ? -1 : 1);
        if (i < 0 || i >= list.length) return;
        e.preventDefault();
        buttons.forEach(function (x) { x.tabIndex = -1; });
        list[i].tabIndex = 0;
        list[i].focus();
      });
    });

    // Refresh every minute while the tab is visible and nothing is open.
    setInterval(function () {
      if (document.visibilityState !== "visible") return;
      if (document.querySelector('.bars [aria-expanded="true"], details.updates[open]')) return;
      location.reload();
    }, 60000);
  });
})();
