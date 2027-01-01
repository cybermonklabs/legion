import { afterAll, beforeAll, beforeEach } from "bun:test";
import type { Server } from "bun";

import { Preview } from "./writes";

interface Seen {
  readonly method: string;
  readonly path: string;
  readonly cookie: string | null;
  readonly body: Record<string, unknown> | undefined;
}

export const seen: Seen[] = [];
export let preview: Server<undefined>;
export let made = 0;
export const held: {
  edges: unknown[];
  blocks: Record<string, number>;
  projects: string[];
  specs: Record<string, string>;
} = {
  blocks: {},
  edges: [],
  projects: ["ACME"],
  specs: {},
};

export const stand = (): Preview => new Preview(new URL(preview.url.origin), "dsession=seeder");

export function useStubPreview(): void {
  beforeAll(start);
  afterAll(stop);
  beforeEach(forget);
}

function start(): void {
  made = 0;
  preview = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const text = await request.text();
      const body = text === "" ? undefined : (JSON.parse(text) as Record<string, unknown>);
      seen.push({
        body,
        cookie: request.headers.get("cookie"),
        method: request.method,
        path: `${url.pathname}${url.search}`,
      });
      made += 1;
      if (request.method === "GET" && url.pathname === "/api/v2/projects") {
        const limit = Number(url.searchParams.get("limit") ?? 50);
        const offset = Number(url.searchParams.get("offset") ?? 0);
        return Response.json({
          items: held.projects
            .slice(offset, offset + limit)
            .map((key) => ({ key, name: `Stand-in ${key}` })),
          limit,
          offset,
          total: held.projects.length,
        });
      }
      if (request.method === "GET" && url.pathname === "/api/v1/references") {
        return Response.json({ edges: held.edges, node: { id: url.searchParams.get("to") } });
      }
      if (request.method === "GET" && url.pathname === "/api/v2/lens-kinds") {
        return Response.json({
          items: [{ id: "best-practice" }, { id: "security" }],
          limit: null,
          offset: 0,
          total: 2,
        });
      }
      const spec = held.specs[/^\/api\/v1\/issues\/([^/]+)$/.exec(url.pathname)?.[1] ?? ""];
      if (request.method === "GET" && spec !== undefined) {
        return Response.json({ key: url.pathname.split("/").at(-1), primary_artifact_id: spec });
      }
      const blocks =
        held.blocks[/^\/api\/v1\/artifacts\/([^/]+)\/blocks$/.exec(url.pathname)?.[1] ?? ""];
      if (request.method === "GET" && blocks !== undefined) {
        return Response.json(
          Array.from({ length: blocks }, (_, index) => ({ id: `b${index + 1}` }))
        );
      }
      const read = /^\/api\/v1\/artifacts\/([^/]+)\/text$/.exec(url.pathname)?.[1];
      if (request.method === "GET" && read !== undefined) {
        return Response.json({ markdown: "", token: `sha256:${read}` });
      }
      if (request.method === "POST" && url.pathname === "/api/v1/issues") {
        return Response.json(
          {
            key: `${String(body?.project)}-${made}`,
            primary_artifact_id: `00000000-0000-4000-8000-${String(made).padStart(12, "0")}`,
          },
          { status: 201 }
        );
      }
      if (request.method === "POST" && url.pathname.endsWith("/artifacts")) {
        return Response.json(
          {
            artifact: {
              id: `00000000-0000-4000-8000-${String(made).padStart(12, "0")}`,
              slug: String(body?.name)
                .toLowerCase()
                .replaceAll(/[^a-z0-9]+/g, "-"),
            },
          },
          { status: 201 }
        );
      }
      if (request.method === "POST") return Response.json({ id: `made-${made}` }, { status: 201 });
      return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
    },
  });
}

function stop(): void {
  preview.stop(true);
}

function forget(): void {
  seen.length = 0;
  held.edges = [];
  held.blocks = {};
  held.projects = ["ACME"];
  held.specs = {};
}
