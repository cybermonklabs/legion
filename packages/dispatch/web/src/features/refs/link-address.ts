import { buildDispatchReference, nodeRouteFromHref, parseNodeReference } from "./routes";

export function hrefTarget(anchor: HTMLAnchorElement): string | null {
  return (anchor.getAttribute("href") ?? "").trim() === "" ? null : anchor.href;
}

export function linkAddress(link: Element): string | undefined {
  const reference = link.getAttribute("data-dispatch-ref");
  if (reference !== null) {
    return reference;
  }
  const target = link.getAttribute("data-dispatch-href");
  if (target !== null) {
    const route = parseNodeReference(target);
    return route === undefined ? target : buildDispatchReference(route);
  }
  if (!(link instanceof HTMLAnchorElement)) {
    return undefined;
  }
  const href = hrefTarget(link);
  if (href === null) {
    return undefined;
  }
  const route = nodeRouteFromHref(href);
  return route === undefined ? href : buildDispatchReference(route);
}
