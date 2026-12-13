/**
 * Puts happy-dom's document in standards mode for a test that draws a formula with KaTeX.
 *
 * KaTeX reads `document.compatMode` once, as it loads, and refuses to draw anything on a page in
 * quirks mode. Dispatch's page is in standards mode (`web/index.html` opens with its doctype), but
 * happy-dom's document has no `compatMode`. KaTeX loads with the Markdown engine's math grammar,
 * since `micromark-extension-math` imports it, so a test file imports this module before anything
 * else it imports.
 */
Object.defineProperty(document, "compatMode", { configurable: true, value: "CSS1Compat" });
