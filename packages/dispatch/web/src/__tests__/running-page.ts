/** The page's running build as a row needs it: a script naming `src`, as the built page's module
 *  script names its entry chunk (`/assets/index-*.js`) or Vite's dev server names `/src/main.tsx`.
 *  Its type keeps the test DOM from loading it. A row removes the element it returns in its
 *  `finally`. */
export function runningPage(src: string): HTMLScriptElement {
  const script = document.createElement("script");
  script.type = "application/json";
  script.src = src;
  document.head.append(script);
  return script;
}
