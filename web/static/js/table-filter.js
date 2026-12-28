(function () {
  function cellText(cell) {
    if (!cell) return "";
    var sel = cell.querySelector("select");
    if (sel && sel.selectedIndex >= 0) {
      return (sel.options[sel.selectedIndex].textContent || "").trim().toLowerCase();
    }
    return (cell.textContent || "").trim().toLowerCase();
  }

  function applyFilter(scope) {
    if (!scope) return;
    var searchEl = scope.querySelector("[data-filter-search]");
    var query = searchEl ? (searchEl.value || "").trim().toLowerCase() : "";
    var colFilters = scope.querySelectorAll("[data-filter-col]");

    var rows = scope.querySelectorAll("tbody tr");
    var items = rows.length > 0 ? rows : scope.querySelectorAll("[data-filter-item]");
    var visible = 0;
    var total = 0;

    items.forEach(function (item) {
      if (item.tagName === "TR" && item.querySelector("td[colspan]")) {
        return;
      }
      total++;

      var show = true;
      if (query) {
        var rowTxt = (item.textContent || "").toLowerCase();
        if (rowTxt.indexOf(query) === -1) {
          show = false;
        }
      }

      if (show && colFilters.length > 0) {
        colFilters.forEach(function (flt) {
          if (!show) return;
          var val = (flt.value || "").trim().toLowerCase();
          if (!val) return;
          var colAttr = flt.getAttribute("data-filter-col");
          if (item.tagName === "TR" && colAttr !== "all") {
            var idx = parseInt(colAttr, 10);
            var txt = cellText(item.children[idx]);
            if (txt.indexOf(val) === -1) {
              show = false;
            }
          } else {
            var txtAll = (item.textContent || "").toLowerCase();
            if (txtAll.indexOf(val) === -1) {
              show = false;
            }
          }
        });
      }

      item.style.display = show ? "" : "none";
      if (show) visible++;
    });

    var countEl = scope.querySelector("[data-filter-count]");
    if (countEl) {
      countEl.textContent = visible + " / " + total + " shown";
    }
  }

  function filterControls(scope) {
    return Array.prototype.slice.call(scope.querySelectorAll("[data-filter-search], [data-filter-col]"));
  }

  function filterStateKey(scopeIndex, controlIndex) {
    return "vf_" + scopeIndex + "_" + controlIndex;
  }

  function restoreFilters() {
    var params = new URLSearchParams(window.location.search);
    var scopes = document.querySelectorAll("[data-filter-scope]");
    scopes.forEach(function (scope, scopeIndex) {
      filterControls(scope).forEach(function (control, controlIndex) {
        var key = filterStateKey(scopeIndex, controlIndex);
        if (params.has(key)) control.value = params.get(key);
      });
      applyFilter(scope);
    });
  }

  function persistFilters() {
    var url = new URL(window.location.href);
    Array.from(url.searchParams.keys()).forEach(function (key) {
      if (key.indexOf("vf_") === 0) url.searchParams.delete(key);
    });
    document.querySelectorAll("[data-filter-scope]").forEach(function (scope, scopeIndex) {
      filterControls(scope).forEach(function (control, controlIndex) {
        var key = filterStateKey(scopeIndex, controlIndex);
        var value = (control.value || "").trim();
        if (value) url.searchParams.set(key, value);
      });
    });
    var nextURL = url.pathname + url.search + url.hash;
    if (nextURL !== window.location.pathname + window.location.search + window.location.hash) {
      window.history.replaceState(window.history.state, "", nextURL);
    }
  }

  function onFilterEvent(e) {
    var target = e.target;
    if (!target || (!target.hasAttribute("data-filter-search") && !target.hasAttribute("data-filter-col"))) {
      return;
    }
    var scope = target.closest("[data-filter-scope]");
    if (scope) {
      applyFilter(scope);
      persistFilters();
    }
  }

  function onContentReady() {
    restoreFilters();
  }

  document.addEventListener("input", onFilterEvent);
  document.addEventListener("change", onFilterEvent);
  document.addEventListener("htmx:afterSwap", onContentReady);
  document.addEventListener("htmx:historyRestore", onContentReady);
  window.addEventListener("pageshow", onContentReady);
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", onContentReady);
  } else {
    onContentReady();
  }
})();
