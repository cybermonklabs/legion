import { expect, test } from "bun:test";
import { readAddress } from "../web/src/address";
import { experimentFirstRead } from "../web/src/surfaces/experiment/first-read";
import { overviewFirstRead } from "../web/src/surfaces/overview/first-read";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";
import { loadFirstReads } from "./first-reads";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";

const searches: Readonly<Record<string, readonly string[]>> = {
  [overviewFirstRead.path]: [
    "",
    "project=DEMO&hours=168",
    "experiment=demo-experiment&hours=168",
    "scope=all&since=2026-12-23T09:00:00.000Z",
    "hours=168&since=2026-12-23T09:00:00.000Z&observedAt=2026-12-24T09:00:00.000Z",
    "experiment=a&experiment=b&from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z",
  ],
  [timelineFirstRead.path]: [
    "experiment=demo-experiment&hours=24",
    "experiment=demo-experiment&hours=168",
    "project=DEMO&hours=24",
    "root=DEMO-3&from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z",
    "experiment=a&experiment=b&hours=168",
  ],
  [experimentFirstRead.path]: [
    "experiment=demo-experiment&hours=24",
    "experiment=demo-experiment&hours=168",
    "experiment=a&from=2025-01-01T00:30:00Z&to=2025-01-02T00:00:00Z",
    "experiment=a&experiment=b&hours=24",
    "hours=168",
    "project=DEMO&hours=24",
  ],
};

test("every page's first reads resolve to GET entries in the server route table", async () => {
  const registry = registerSurfaces(await loadSurfaceModules(), () => {
    throw new Error("Reading the route table must not query the store");
  });
  const model = registry.openWriter(":memory:");
  try {
    const routes = registry.routes({
      model,
      sources: {
        async *issues() {},
        async *memberships() {},
        async *activity() {},
        async *intervals() {},
        async *markers() {},
        async coverage() {
          return [];
        },
        async transcript() {
          return [];
        },
      },
    });
    const paths = routes
      .filter(({ method }) => method === undefined || method === "GET")
      .map(({ path }) => path);
    const pages = await loadFirstReads();
    expect<string[]>(pages.map(({ path }) => path).sort()).toEqual(Object.keys(searches).sort());
    for (const page of pages) {
      for (const search of searches[page.path] ?? []) {
        const address = `${page.path}${search ? `?${search}` : ""}`;
        const { selection, queryParameters } = readAddress(page.path, search, page.queryParameters);
        if (!selection) throw new Error(`Invalid fixture URL ${address}`);
        const read = page.read(selection, queryParameters);
        if (!read || !paths.includes(read.path)) {
          throw new Error(
            `${address} starts ${read?.path ?? "no read"}, which the server route table does not serve`
          );
        }
      }
    }
  } finally {
    model.close();
  }
});
