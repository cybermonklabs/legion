export function runningPage(src: string): HTMLScriptElement {
  const script = document.createElement("script");
  script.type = "application/json";
  script.src = src;
  document.head.append(script);
  return script;
}
