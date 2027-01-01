export function fault(name: string): boolean {
  try {
    return localStorage.getItem("listpane.fault") === name;
  } catch {
    return false;
  }
}

if (typeof document !== "undefined") {
  const rules: Record<string, string> = {
    sidecut: `main [data-inbox-row]{margin-left:-60px}`,
    wide: `[data-testid="inbox-pane"]{min-width:900px}`,
  };
  for (const [name, css] of Object.entries(rules)) {
    if (!fault(name)) continue;
    const style = document.createElement("style");
    style.textContent = css;
    document.documentElement.append(style);
  }
  if (fault("covered")) {
    addEventListener("load", () => {
      const cover = document.createElement("div");
      cover.dataset.testid = "planted-cover";
      cover.style.cssText = "position:fixed;right:0;top:0;bottom:0;width:120px;z-index:9999;background:red";
      document.body.append(cover);
    });
  }
}
