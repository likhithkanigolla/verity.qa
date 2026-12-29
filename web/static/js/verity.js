// Lightweight client-side shell interactions (sidebar collapse, popovers, search filter, HTMX CSRF).
// Business data and navigation are driven by Go templates and HTMX.
(function () {
  function setThemeMode(theme, persist) {
    document.documentElement.setAttribute("data-theme", theme);
    document.querySelectorAll("[data-theme-toggle]").forEach(function (button) {
      var dark = theme === "dark";
      button.setAttribute("aria-pressed", dark ? "true" : "false");
      button.setAttribute("aria-label", dark ? "Switch to light mode" : "Switch to dark mode");
      button.setAttribute("title", dark ? "Switch to light mode" : "Switch to dark mode");
      var label = button.querySelector("[data-theme-label]");
      var moon = button.querySelector('[data-theme-icon="moon"]');
      var sun = button.querySelector('[data-theme-icon="sun"]');
      if (label) label.textContent = dark ? "Light mode" : "Dark mode";
      if (moon) moon.classList.toggle("d-none", dark);
      if (sun) sun.classList.toggle("d-none", !dark);
    });
    if (persist) {
      try { localStorage.setItem("verity_theme", theme); } catch (e) {}
    }
  }

  document.addEventListener("click", function (event) {
    var target = event.target;
    var button = target instanceof Element ? target.closest("[data-theme-toggle]") : null;
    if (!button) return;
    event.preventDefault();
    var theme = document.documentElement.getAttribute("data-theme") === "dark" ? "light" : "dark";
    setThemeMode(theme, true);
  });

  document.addEventListener("DOMContentLoaded", function () {
    setThemeMode(document.documentElement.getAttribute("data-theme") || "light", false);
  });

  // Attach per-session CSRF token to all HTMX requests.
  document.addEventListener("htmx:configRequest", function (event) {
    var meta = document.querySelector('meta[name="csrf-token"]');
    if (meta && meta.content) {
      event.detail.headers["X-CSRF-Token"] = meta.content;
    }
  });

  document.addEventListener("click", function (event) {
    var target = event.target;
    var option = target instanceof Element ? target.closest("[data-execution-status-option]") : null;
    if (!option) return;

    var picker = option.closest("[data-execution-status-picker]");
    if (!picker) return;
    var value = option.getAttribute("data-status-value") || "";
    var statusClass = option.getAttribute("data-status-class") || "";
    var valueInput = picker.querySelector("[data-execution-status-value]");
    var trigger = picker.querySelector("[data-execution-status-trigger]");
    var label = picker.querySelector("[data-execution-status-label]");
    if (!valueInput || !trigger || !label) return;

    valueInput.value = value;
    label.textContent = value;
    ["v-badge-neutral", "v-badge-na", "v-badge-progress", "v-badge-pass", "v-badge-fail", "v-badge-blocked"].forEach(function (className) {
      trigger.classList.remove(className);
    });
    if (["v-badge-neutral", "v-badge-na", "v-badge-progress", "v-badge-pass", "v-badge-fail", "v-badge-blocked"].indexOf(statusClass) !== -1) {
      trigger.classList.add(statusClass);
    }

    picker.querySelectorAll("[data-execution-status-option]").forEach(function (item) {
      var selected = item === option;
      item.setAttribute("aria-checked", selected ? "true" : "false");
      var check = item.querySelector("[data-status-check]");
      if (check) check.textContent = selected ? "\u2713" : "";
    });

    if (window.bootstrap && window.bootstrap.Dropdown) {
      window.bootstrap.Dropdown.getOrCreateInstance(trigger).hide();
    }
  });

  document.addEventListener("click", function (event) {
    var target = event.target;
    var button = target instanceof Element ? target.closest("[data-mention-add]") : null;
    if (!button) return;
    var form = button.closest("form");
    var picker = form && form.querySelector("[data-mention-picker]");
    var body = form && form.querySelector('textarea[name="body"]');
    var ids = form && form.querySelector("[data-mention-ids]");
    var feedback = form && form.querySelector("[data-mention-feedback]");
    var option = picker && picker.options[picker.selectedIndex];
    if (!picker || !body || !ids || !option || !option.value) {
      if (feedback) feedback.textContent = "Choose a teammate first.";
      return;
    }

    var mentionID = option.value;
    var mentionName = option.getAttribute("data-mention-name") || option.textContent.trim();
    var selectedIDs = ids.value ? ids.value.split(",") : [];
    if (selectedIDs.indexOf(mentionID) !== -1) {
      if (feedback) feedback.textContent = "That teammate is already tagged.";
      return;
    }
    var allAlreadySelected = selectedIDs.indexOf("all") !== -1;
    if (allAlreadySelected && mentionID !== "all") {
      if (feedback) feedback.textContent = "@all already includes this teammate.";
      return;
    }
    var explicitCount = selectedIDs.filter(function (selectedID) { return selectedID !== "all"; }).length;
    if (mentionID !== "all" && explicitCount >= 10) {
      if (feedback) feedback.textContent = "You can tag up to 10 teammates.";
      return;
    }

    var currentBody = body.value.replace(/\s+$/, "");
    body.value = (currentBody ? currentBody + " " : "") + "@" + mentionName + " ";
    ids.value = selectedIDs.concat([mentionID]).join(",");
    picker.selectedIndex = 0;
    if (feedback) feedback.textContent = mentionID === "all" ? "Everyone in this project will be notified." : "Mention added.";
    body.focus();
  });

  // Attach pasted clipboard images to the evidence input in the current form.
  document.addEventListener("paste", function (event) {
    var target = event.target;
    var form = target instanceof Element ? target.closest("form") : null;
    var input = form && form.querySelector('input[type="file"][name="evidence"][data-evidence-paste]');
    if (!input) {
      var activeTarget = document.activeElement;
      var activeForm = activeTarget instanceof Element ? activeTarget.closest("form") : null;
      input = activeForm && activeForm.querySelector('input[type="file"][name="evidence"][data-evidence-paste]');
    }
    if (!input) {
      var visibleInputs = Array.prototype.filter.call(
        document.querySelectorAll('input[type="file"][name="evidence"][data-evidence-paste]'),
        function (candidate) { return candidate.getClientRects().length > 0; }
      );
      if (visibleInputs.length === 1) input = visibleInputs[0];
      if (visibleInputs.length > 1) {
        var openModal = document.querySelector(".modal.show");
        input = openModal && openModal.querySelector('input[type="file"][name="evidence"][data-evidence-paste]');
      }
    }
    if (!input || !event.clipboardData || !event.clipboardData.items) return;
    form = input.closest("form");

    var extensions = {
      "image/png": "png",
      "image/jpeg": "jpg",
      "image/gif": "gif",
      "image/webp": "webp"
    };
    var files = [];
    Array.prototype.forEach.call(event.clipboardData.items, function (item) {
      var type = (item.type || "").toLowerCase();
      if (item.kind !== "file" || type.indexOf("image/") !== 0) return;
      var extension = extensions[type];
      var blob = item.getAsFile();
      if (!blob || !extension) return;
      files.push(new File([blob], "clipboard-image-" + Date.now() + "." + extension, { type: type }));
    });
    var status = form.querySelector("[data-evidence-paste-status]");
    var unsupportedImage = Array.prototype.some.call(event.clipboardData.items, function (item) {
      var type = (item.type || "").toLowerCase();
      return item.kind === "file" && type.indexOf("image/") === 0 && !extensions[type];
    });
    if (files.length === 0 && !unsupportedImage) return;

    event.preventDefault();
    if (unsupportedImage) {
      if (status) status.textContent = "Clipboard image format not supported; use PNG, JPG, GIF, or WebP.";
      return;
    }

    if (typeof DataTransfer === "undefined") {
      if (status) status.textContent = "Clipboard paste is not supported in this browser; use the file picker.";
      return;
    }

    var transfer = new DataTransfer();
    if (input.multiple) {
      Array.prototype.forEach.call(input.files, function (file) { transfer.items.add(file); });
      files.forEach(function (file) { transfer.items.add(file); });
    } else {
      transfer.items.add(files[0]);
    }
    input.files = transfer.files;
    input.dispatchEvent(new Event("change", { bubbles: true }));
    if (status) {
      status.textContent = "Pasted " + files.length + (files.length === 1 ? " image." : " images.");
    }
  });

  // Allow server responses with HX-Trigger: closeModals to dismiss open Bootstrap modals.
  document.addEventListener("closeModals", function () {
    if (!window.bootstrap) return;
    document.querySelectorAll(".modal.show").forEach(function (el) {
      var instance = window.bootstrap.Modal.getInstance(el);
      if (instance) instance.hide();
    });
  });

  document.addEventListener("DOMContentLoaded", function () {
    var sidebar = document.getElementById("app-sidebar");
    var collapseBtn = document.getElementById("sidebar-collapse-btn");
    var expandBtn = document.getElementById("sidebar-expand-btn");
    var SIDEBAR_KEY = "verity_sidebar_collapsed";

    function setCollapsed(collapsed) {
      if (!sidebar) return;
      sidebar.classList.toggle("is-collapsed", collapsed);
      if (expandBtn) {
        expandBtn.classList.toggle("d-none", !collapsed);
      }
      try {
        localStorage.setItem(SIDEBAR_KEY, collapsed ? "1" : "0");
      } catch (e) {}
    }

    try {
      if (localStorage.getItem(SIDEBAR_KEY) === "1") {
        setCollapsed(true);
      }
    } catch (e) {}

    if (collapseBtn) {
      collapseBtn.addEventListener("click", function () {
        setCollapsed(true);
      });
    }
    if (expandBtn) {
      expandBtn.addEventListener("click", function () {
        setCollapsed(false);
      });
    }

    // Global Search Modal (⌘K / Ctrl+K + search button)
    var globalSearchModalEl = document.getElementById("globalSearchModal");
    var globalSearchInput = document.getElementById("global-search-input");
    var globalSearchResults = document.getElementById("global-search-results");
    var globalSearchEmpty = document.getElementById("global-search-empty");

    if (globalSearchModalEl && globalSearchInput && globalSearchResults) {
      var globalItems = Array.prototype.slice.call(globalSearchResults.querySelectorAll("[data-global-search-item]"));

      function filterGlobalSearch() {
        var q = (globalSearchInput.value || "").trim().toLowerCase();
        var hits = 0;
        globalItems.forEach(function (el) {
          var lbl = (el.getAttribute("data-global-search-item") || "").toLowerCase();
          var show = !q || lbl.indexOf(q) !== -1;
          el.classList.toggle("d-none", !show);
          if (show) hits++;
        });
        if (globalSearchEmpty) {
          globalSearchEmpty.classList.toggle("d-none", hits > 0);
        }
      }

      globalSearchInput.addEventListener("input", filterGlobalSearch);
      globalSearchModalEl.addEventListener("shown.bs.modal", function () {
        globalSearchInput.value = "";
        filterGlobalSearch();
        globalSearchInput.focus();
      });

      document.addEventListener("keydown", function (e) {
        if ((e.metaKey || e.ctrlKey) && (e.key === "k" || e.key === "K")) {
          e.preventDefault();
          if (window.bootstrap && window.bootstrap.Modal) {
            window.bootstrap.Modal.getOrCreateInstance(globalSearchModalEl).show();
          }
        }
      });
    }

    // Notification & profile popovers
    var notifBtn = document.getElementById("notif-toggle-btn");
    var notifPanel = document.getElementById("notif-popover");
    var notifClose = document.getElementById("notif-close-btn");

    if (notifBtn && notifPanel) {
      notifBtn.addEventListener("click", function () {
        notifPanel.classList.toggle("d-none");
      });
    }
    document.addEventListener("htmx:afterSwap", function () {
      var notifContent = document.getElementById("notif-content");
      var notifDot = notifBtn && notifBtn.querySelector(".v-notif-dot");
      if (!notifContent || !notifDot) return;
      var unread = parseInt(notifContent.getAttribute("data-unread-count") || "0", 10);
      notifDot.classList.toggle("d-none", !unread || unread < 1);
    });
    if (notifClose && notifPanel) {
      notifClose.addEventListener("click", function () {
        notifPanel.classList.add("d-none");
      });
    }

    var profileBtn = document.getElementById("profile-toggle-btn");
    var profileMenu = document.getElementById("profile-popover");
    var profileClose = document.getElementById("profile-close-btn");

    if (profileBtn && profileMenu) {
      profileBtn.addEventListener("click", function () {
        profileMenu.classList.toggle("d-none");
      });
    }
    if (profileClose && profileMenu) {
      profileClose.addEventListener("click", function () {
        profileMenu.classList.add("d-none");
      });
    }

    // In-platform evidence preview modal
    var previewModalEl = document.getElementById("evidencePreviewModal");
    var previewTitle = document.getElementById("evidencePreviewTitle");
    var previewBody = document.getElementById("evidencePreviewBody");
    var previewDownload = document.getElementById("evidencePreviewDownload");
    if (previewModalEl && previewBody) {
      document.addEventListener("click", function (e) {
        var trigger = e.target.closest("[data-evidence-preview]");
        if (!trigger) return;
        e.preventDefault();
        var url = trigger.getAttribute("data-url") || "";
        var metaBP = document.querySelector('meta[name="base-path"]');
        var bp = metaBP ? metaBP.getAttribute("content") : "";
        if (bp && url.indexOf("/") === 0 && url.indexOf("//") !== 0 && url.indexOf(bp + "/") !== 0) {
          url = bp + url;
        }
        var name = trigger.getAttribute("data-name") || "Evidence";
        var ctype = (trigger.getAttribute("data-ctype") || "").toLowerCase();
        var inlineUrl = url + (url.indexOf("?") === -1 ? "?inline=1" : "&inline=1");

        if (previewTitle) previewTitle.textContent = name;
        if (previewDownload) previewDownload.setAttribute("href", url);
        previewBody.innerHTML = "";

        var lowerName = name.toLowerCase();
        if (ctype.indexOf("image/") === 0 || /\.(png|jpe?g|gif|webp)$/.test(lowerName)) {
          var img = document.createElement("img");
          img.src = inlineUrl;
          img.alt = name;
          img.style.maxWidth = "100%";
          img.style.maxHeight = "70vh";
          img.style.borderRadius = "6px";
          previewBody.appendChild(img);
        } else if (ctype.indexOf("video/") === 0 || /\.(mp4|webm|mov|ogg|m4v)$/.test(lowerName)) {
          var vid = document.createElement("video");
          vid.src = inlineUrl;
          vid.controls = true;
          vid.autoplay = true;
          vid.style.maxWidth = "100%";
          vid.style.maxHeight = "70vh";
          vid.style.borderRadius = "6px";
          previewBody.appendChild(vid);
        } else {
          var frame = document.createElement("iframe");
          frame.src = inlineUrl;
          frame.title = name;
          frame.style.width = "100%";
          frame.style.height = "70vh";
          frame.style.border = "0";
          frame.style.background = "#ffffff";
          previewBody.appendChild(frame);
        }

        if (window.bootstrap && window.bootstrap.Modal) {
          window.bootstrap.Modal.getOrCreateInstance(previewModalEl).show();
        }
      });

      previewModalEl.addEventListener("hidden.bs.modal", function () {
        previewBody.innerHTML = "";
      });
    }

    // Sidebar searchable project selector
    var projBtn = document.getElementById("project-switcher-btn");
    var projMenu = document.getElementById("project-switcher-menu");
    var projSearch = document.getElementById("project-switcher-search");
    if (projBtn && projMenu) {
      projBtn.addEventListener("click", function (e) {
        e.stopPropagation();
        var hidden = projMenu.classList.toggle("d-none");
        projBtn.setAttribute("aria-expanded", hidden ? "false" : "true");
        if (!hidden && projSearch) {
          projSearch.value = "";
          projMenu.querySelectorAll(".v-proj-opt").forEach(function (el) { el.style.display = ""; });
          setTimeout(function () { projSearch.focus(); }, 20);
        }
      });
      if (projSearch) {
        projSearch.addEventListener("input", function () {
          var q = (projSearch.value || "").trim().toLowerCase();
          projMenu.querySelectorAll(".v-proj-opt").forEach(function (el) {
            var lbl = (el.getAttribute("data-proj-label") || "").toLowerCase();
            el.style.display = !q || lbl.indexOf(q) !== -1 ? "" : "none";
          });
        });
      }
      document.addEventListener("click", function (e) {
        if (!projMenu.classList.contains("d-none") && !projMenu.contains(e.target) && !projBtn.contains(e.target)) {
          projMenu.classList.add("d-none");
          projBtn.setAttribute("aria-expanded", "false");
        }
      });
    }
  });
})();
