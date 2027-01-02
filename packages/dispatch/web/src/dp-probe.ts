type ProbeWindow = Window & { __dp?: string[]; __dpOut?: Map<number, string> };

const inBrowser = typeof window !== "undefined";
const probeWindow = (inBrowser ? window : {}) as ProbeWindow;

export function dpProbe(line: string): void {
  if (!inBrowser) return;
  probeWindow.__dp ??= [];
  const lines = probeWindow.__dp;
  lines.push(`${Math.round(performance.now())} ${line}`);
  if (lines.length > 800) lines.splice(0, lines.length - 800);
}

const NAMED = [
  "id",
  "data-testid",
  "role",
  "aria-label",
  "aria-haspopup",
  "aria-expanded",
  "aria-modal",
  "type",
  "data-anchored-panel",
  "data-waiting-panel",
  "data-tree-row",
  "hidden",
];

export function describeEl(element: EventTarget | null | undefined): string {
  if (!inBrowser || !(element instanceof Element)) return String(element);
  const bits = [element.tagName.toLowerCase()];
  for (const name of NAMED) {
    const value = element.getAttribute(name);
    if (value !== null) bits.push(`${name}=${value.slice(0, 40)}`);
  }
  const shown = element instanceof HTMLElement ? element.checkVisibility() : "?";
  bits.push(`seen=${shown}`, `conn=${element.isConnected}`);
  const holder = element.parentElement?.closest(
    "[data-anchored-panel], [role=dialog], [data-testid=desktop-margin-shell], [data-issue-head], header"
  );
  if (holder) {
    const shownHolder = holder instanceof HTMLElement ? holder.checkVisibility() : "?";
    bits.push(
      `in=${holder.tagName.toLowerCase()}[${holder.getAttribute("data-testid") ?? holder.getAttribute("role") ?? ""}] inSeen=${shownHolder}`
    );
  }
  return bits.join(" ");
}

function install(): void {
  probeWindow.__dpOut ??= new Map();
  const outstandingReads = probeWindow.__dpOut;
  let nextRead = 0;
  const realFetch = window.fetch.bind(window);
  window.fetch = Object.assign((input: RequestInfo | URL, init?: RequestInit) => {
    const id = nextRead;
    nextRead += 1;
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const method = init?.method ?? (input instanceof Request ? input.method : "GET");
    outstandingReads.set(id, `${method} ${url.replace(location.origin, "")}`);
    return realFetch(input, init).finally(() => outstandingReads.delete(id));
  }, window.fetch);


  document.addEventListener("focusin", (event) => dpProbe(`focusin ${describeEl(event.target)}`), true);
  document.addEventListener(
    "focusout",
    (event) => dpProbe(`focusout ${describeEl(event.target)} to=${describeEl(event.relatedTarget)}`),
    true
  );
  window.addEventListener(
    "keydown",
    (event) => {
      if (event.key !== "M" && event.key !== "m") return;
      dpProbe(
        `capture ${event.key} prevented=${event.defaultPrevented} width=${window.innerWidth} target=${describeEl(event.target)} active=${describeEl(document.activeElement)} out=${outstanding()}`
      );
    },
    true
  );
}

const outstandingReads: Map<number, string> = probeWindow.__dpOut ?? new Map();
if (inBrowser) install();

export function outstanding(): string {
  return [...(probeWindow.__dpOut ?? outstandingReads).values()].join(" | ");
}
