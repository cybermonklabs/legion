
test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.addEventListener("focusin", (event) => {
      const field = event.target;
      if (field instanceof HTMLTextAreaElement && field.closest('[data-testid="margin-sheet"]')) {
        field.blur();
      }
    }, { capture: true });
  });
});
