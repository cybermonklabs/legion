
test.beforeEach(async ({ page }, info) => {
  await page.addInitScript(({ tab }) => {
    if (tab) {
      const untab = () => {
        for (const link of document.querySelectorAll('a[href^="/issues/"]')) {
          if (link.getAttribute("tabindex") !== "-1") link.setAttribute("tabindex", "-1");
        }
      };
      new MutationObserver(untab).observe(document, { childList: true, subtree: true, attributes: true });
      return;
    }
    const stopLink = (event: Event) => {
      if (!(event.target instanceof Element) || !event.target.closest("a[href]")) return;
      event.preventDefault();
      event.stopImmediatePropagation();
    };
    for (const event of ["pointerdown", "pointerup", "mousedown", "mouseup", "click", "touchstart", "touchend"]) {
      window.addEventListener(event, stopLink, { capture: true, passive: false });
    }
  }, { tab: info.title.includes("Tab reaches") });
});
