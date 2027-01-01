export const authoredAttributes = new WeakMap<Element, ReadonlyMap<string, string>>();

export function readAuthoredAttributes(element: Element): ReadonlyMap<string, string> | undefined {
  return authoredAttributes.get(element);
}
