(function () {
  function fallbackCopy(text) {
    var area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.left = "-9999px";
    area.style.top = "0";
    document.body.appendChild(area);
    area.select();

    var ok = false;
    try {
      ok = document.execCommand("copy");
    } catch (_) {
      ok = false;
    }

    document.body.removeChild(area);
    return ok;
  }

  async function copyText(text) {
    if (!text) return false;

    if (navigator.clipboard && navigator.clipboard.writeText) {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch (_) {
        return fallbackCopy(text);
      }
    }

    return fallbackCopy(text);
  }

  document.addEventListener("click", async function (event) {
    var button = event.target && event.target.closest("[data-copy]");
    if (!button) return;

    var previous = button.dataset.copyLabel || button.textContent;
    button.dataset.copyLabel = previous;

    var ok = await copyText(button.dataset.copy);
    button.textContent = ok ? "Copied" : "Copy failed";

    window.setTimeout(function () {
      button.textContent = previous;
    }, 1200);
  });

  document.addEventListener("keydown", function (event) {
    var input = document.querySelector("[data-package-search]");
    if (!input || event.key !== "/") return;

    var active = document.activeElement;
    var tag = active && active.tagName;
    var editable = active && (
      active.isContentEditable ||
      tag === "INPUT" ||
      tag === "TEXTAREA" ||
      tag === "SELECT"
    );

    if (editable) return;
    event.preventDefault();
    input.focus();
  });
})();
