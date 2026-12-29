const SVG_NAMESPACE = "http://www.w3.org/2000/svg";

const ALLOWED_ELEMENTS: ReadonlySet<string> = new Set([
  "svg",
  "defs",
  "g",
  "marker",
  "path",
  "line",
  "polyline",
  "polygon",
  "rect",
  "circle",
  "ellipse",
  "text",
  "tspan",
  "title",
  "desc",
  "style",
]);

export function mermaidSvgElement(markup: string, document: Document): SVGSVGElement {
  const svg = sanitizeMermaidSvg(markup, document);
  svg.setAttribute("role", "img");
  svg.setAttribute("aria-label", "Rendered Mermaid diagram");
  return svg;
}

export type MermaidDrawing = { svg: SVGSVGElement } | { error: string } | { unavailable: true };

export type MermaidDrawer = (source: string, draw: (drawing: MermaidDrawing) => void) => () => void;

export function showMermaidSvg(host: HTMLElement, svg: SVGSVGElement, sheet: string): void {
  const document = host.ownerDocument;
  const root = host.shadowRoot ?? host.attachShadow({ mode: "open" });
  const style = document.createElement("style");
  style.textContent = sheet;
  root.replaceChildren(style, document.importNode(svg, true));
}

export function sanitizeMermaidSvg(markup: string, document: Document): SVGSVGElement {
  const view = document.defaultView;
  if (view === null) throw new Error("sanitizeMermaidSvg needs a document that has a window");
  const parsed = new view.DOMParser().parseFromString(markup, "image/svg+xml");
  const svg: Element = parsed.documentElement;
  if (
    parsed.getElementsByTagName("parsererror").length > 0 ||
    svg.namespaceURI !== SVG_NAMESPACE ||
    svg.localName !== "svg"
  ) {
    throw new Error("Invalid SVG output");
  }
  sanitizeElement(svg);
  return document.adoptNode(svg) as SVGSVGElement;
}

const LOCAL_URL = /url\s*\(\s*(["']?)#[^"'()\s]*\1\s*\)/gi;
const FETCHING_FUNCTION = /\\|(?:url|image-set|image|cross-fade|src|element)\s*\(/i;

const IMPORT_RULE =
  /@import\s*(?:url\(\s*(?:"[^"]*"|'[^']*'|[^"')]*)\s*\)|"[^"]*"|'[^']*')[^;]*(?:;|$)/gi;

function sanitizeElement(element: Element): void {
  for (const attribute of Array.from(element.attributes)) {
    const name = attribute.name.toLowerCase();
    const localName = attribute.localName.toLowerCase();
    const fetches =
      !localName.startsWith("data-") &&
      FETCHING_FUNCTION.test(attribute.value.replace(LOCAL_URL, ""));
    if (name.startsWith("on") || localName.startsWith("on") || localName === "href" || fetches) {
      element.removeAttributeNode(attribute);
    }
  }
  if (element.localName === "style") {
    element.textContent = (element.textContent ?? "").replace(IMPORT_RULE, "");
    return;
  }
  for (const child of Array.from(element.children)) {
    const allowed = child.namespaceURI === SVG_NAMESPACE && ALLOWED_ELEMENTS.has(child.localName);
    if (allowed) sanitizeElement(child);
    else child.remove();
  }
}
