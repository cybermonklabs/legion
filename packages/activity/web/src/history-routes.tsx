import history from "./surfaces/history/index";

/**
 * The surfaces of the history server's build (`bun run build:history`), which puts this module in
 * place of routes.tsx: the issue history page alone, also at `/`.
 */
export const surfaces = [history];

export function resolveSurface(path: string) {
  return path === "/" || path === history.path ? history : undefined;
}
