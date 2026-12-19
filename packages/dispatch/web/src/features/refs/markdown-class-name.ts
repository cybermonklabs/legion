/** `.dispatch-markdown` in styles.css overrides Tailwind Typography's fixed palette, heading
 * scale and font size, so a rendered body takes the surrounding text's size and colour. A module
 * of its own, so a module the table part loads (`copy-references.ts`) reads it without importing
 * the engine that loads that part (`markdown-engine.ts`). */
export const markdownClassName = "dispatch-markdown prose prose-sm break-words";
