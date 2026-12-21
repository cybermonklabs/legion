/** The classes on `element` that draw its words in capitals (`uppercase`) or spaced as capitals
 *  are (`tracking-*`). A label written in sentence case shows as written only where this is
 *  empty: the readers of the issue list, the Board, the Inbox and the issue page found headings
 *  shouting in capitals beside the sentence-case words around them. */
export function capitalClasses(element: Element): string[] {
  return [...element.classList].filter(
    (token) => token === "uppercase" || token.startsWith("tracking-")
  );
}
