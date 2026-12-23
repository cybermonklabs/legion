export type Reachable = "answer" | "online" | "socket";

const listeners = new Set<(reachable: Reachable, route: string | undefined) => void>();

const lostRoutes = new Set<string>();

let socketLost = false;

export function routeOf(method: string | undefined, path: string): string {
  return `${(method ?? "GET").toUpperCase()} ${path}`;
}

export function unreachable(route?: string): void {
  if (route === undefined) {
    socketLost = true;
    return;
  }
  if (!route.startsWith("GET ") && !route.startsWith("HEAD ")) lostRoutes.add(route);
}

export function reachable(how: Reachable, route?: string): void {
  if (how === "answer" && (route === undefined || !lostRoutes.delete(route))) return;
  if (how === "socket") {
    if (!socketLost) return;
    socketLost = false;
  }
  for (const listener of [...listeners]) listener(how, how === "answer" ? route : undefined);
}

export function resetReachability(): void {
  lostRoutes.clear();
  socketLost = false;
}

const online = () => reachable("online");

export function onReachable(
  listener: (how: Reachable, route: string | undefined) => void
): () => void {
  if (listeners.size === 0 && typeof window !== "undefined") {
    window.addEventListener("online", online);
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && typeof window !== "undefined") {
      window.removeEventListener("online", online);
    }
  };
}
