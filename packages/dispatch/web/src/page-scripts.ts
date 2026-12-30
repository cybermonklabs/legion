import { ROUTES } from "./route-data";

export const SIGNED_IN_KEY = "dispatch.signed-in";

export const PAGE_SCRIPTS_ID = "dispatch-page-scripts";

export interface PageScripts {
  readonly files: readonly string[];
  readonly routes: Readonly<Record<string, readonly number[]>>;
}

export function rememberSignedIn(signedIn: boolean): void {
  try {
    if (!signedIn) {
      window.localStorage.removeItem(SIGNED_IN_KEY);
    } else if (window.localStorage.getItem(SIGNED_IN_KEY) !== "1") {
      window.localStorage.setItem(SIGNED_IN_KEY, "1");
    }
  } catch {
    return;
  }
}

const isSplat = (segment: string) => segment === "*";

function routerScore(path: string): number {
  const segments = path.split("/");
  const initial = segments.length + (segments.some(isSplat) ? -2 : 0);
  return segments
    .filter((segment) => !isSplat(segment))
    .reduce(
      (score, segment) => score + (/^:[\w-]+$/.test(segment) ? 3 : segment === "" ? 1 : 10),
      initial
    );
}

function routerPattern(path: string): RegExp {
  const source = `^${path
    .replace(/\/*\*?$/, "")
    .replace(/^\/*/, "/")
    .replace(/[\\.*+^${}|()[\]]/g, "\\$&")
    .replace(/\/:([\w-]+)/g, "/([^\\/]+)")}`;
  const end = !path.endsWith("*")
    ? "\\/*$"
    : path === "*" || path === "/*"
      ? "(.*)$"
      : "(?:\\/(.+)|\\/*)$";
  return new RegExp(`${source}${end}`, "i");
}

const RANKED_PATHS = ROUTES.flatMap((route) => route.paths.map((path) => ({ id: route.id, path })))
  .map((entry, index) => ({ ...entry, index, score: routerScore(entry.path) }))
  .sort((a, b) => b.score - a.score || a.index - b.index)
  .map(({ id, path }) => ({ id, pattern: routerPattern(path) }));

function decodedPath(pathname: string): string {
  try {
    return pathname
      .split("/")
      .map((part) => decodeURIComponent(part).replace(/\//g, "%2F"))
      .join("/");
  } catch {
    return pathname;
  }
}

export function routeIdAt(pathname: string): string | undefined {
  const path = decodedPath(pathname || "/");
  return RANKED_PATHS.find(({ pattern }) => pattern.test(path))?.id;
}

function isPageScripts(value: unknown): value is PageScripts {
  if (typeof value !== "object" || value === null) return false;
  const { files, routes } = value as Partial<Record<keyof PageScripts, unknown>>;
  return (
    Array.isArray(files) &&
    files.every((file) => typeof file === "string" && file.startsWith("/assets/")) &&
    typeof routes === "object" &&
    routes !== null &&
    Object.values(routes).every(
      (indexes) =>
        Array.isArray(indexes) &&
        indexes.every((index) => Number.isInteger(index) && index >= 0 && index < files.length)
    )
  );
}

function servedPageScripts(): PageScripts | undefined {
  const text = document.getElementById(PAGE_SCRIPTS_ID)?.textContent;
  if (text === undefined || text === null) return undefined;
  try {
    const parsed: unknown = JSON.parse(text);
    return isPageScripts(parsed) ? parsed : undefined;
  } catch {
    return undefined;
  }
}

function signedInHere(): boolean {
  try {
    return window.localStorage.getItem(SIGNED_IN_KEY) === "1";
  } catch {
    return false;
  }
}

export function hintPageScripts(pathname = window.location.pathname): void {
  const served = servedPageScripts();
  const id = routeIdAt(pathname);
  if (served === undefined || id === undefined || !Object.hasOwn(served.routes, id)) return;
  for (const index of served.routes[id] ?? []) {
    const link = document.createElement("link");
    link.rel = "modulepreload";
    link.crossOrigin = "";
    link.href = new URL(served.files[index] ?? "", window.location.origin).href;
    document.head.append(link);
    void fetch(new URL(served.files[index] ?? "", window.location.origin), {
      credentials: "same-origin",
    })
      .then((answer) => answer.arrayBuffer())
      .catch(() => undefined);
  }
}

export function pageScriptsElement(scripts: PageScripts): string {
  const data = JSON.stringify(scripts).replaceAll("<", "\\u003c");
  return `<script id="${PAGE_SCRIPTS_ID}" type="application/json">${data}</script>`;
}
