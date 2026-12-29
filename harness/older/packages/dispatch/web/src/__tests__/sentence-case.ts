export function capitalClasses(element: Element): string[] {
  return [...element.classList].filter(
    (token) => token === "uppercase" || token.startsWith("tracking-")
  );
}
