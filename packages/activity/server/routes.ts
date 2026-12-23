import type { Store } from "./store";
import type { readTree } from "./views/tree";

export interface RouteContext {
  request: Request;
  url: URL;
  store: Store;
  tree: typeof readTree;
}

export interface Route {
  method: "GET" | "POST";
  path: `/api/${string}`;
  handle(context: RouteContext): Response | Promise<Response>;
}

export class RequestError extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly stage = status === 404 || status === 405
      ? "routing"
      : status < 500
        ? "validation"
        : "server"
  ) {
    super(message);
  }
}
