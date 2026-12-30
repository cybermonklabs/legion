import { expect, test } from "bun:test";
import { callerHeader, createHandler } from "./http";
import { createSources } from "./sources";
import type { StoreReader } from "./sources/store";
import { loadSurfaceModules } from "./surface-modules";
import { registerSurfaces } from "./surface-registry";
import { beforeChangeCase } from "./surfaces/change-effect/test-case";
import { checkinSections } from "./surfaces/overview/checkin/contract";

const from = Date.parse("2025-01-01T00:00:00.000Z");
const to = Date.parse("2025-01-02T00:00:00.000Z");
const headers = { [callerHeader]: "reader@example.invalid" };

interface Answer {
  route: string;
  status: number;
  read: boolean;
  declared: boolean;
}

async function observe(): Promise<Answer[]> {
  let current = "";
  const reads = new Set<string>();
  const store = Object.assign(
    (() => {
      reads.add(current);
      return (async function* () {})();
    }) as unknown as StoreReader,
    {
      async proveReplica() {
        reads.add(current);
      },
    }
  );
  const registry = registerSurfaces(await loadSurfaceModules(), store);
  const model = registry.openWriter(":memory:");
  try {
    const generation = "observed";
    model.db.run(
      "UPDATE generation SET id = ?, start_at = ?, end_at = ?, observed_at = ?, published_at = ?, session_spans_generation_id = ?",
      [generation, from, to, to, to, generation]
    );
    model.db.run("INSERT INTO issues VALUES ('DEMO-1', 'DEMO', 'Observed issue', 'testing')");
    model.db.run(
      "INSERT INTO memberships VALUES ('DEMO-1', 'host-a', 'session-a', 'Observed session', 'worker', ?, ?, 'title')",
      [from, to]
    );
    model.db.run("INSERT INTO session_spans VALUES ('host-a', 'session-a', ?, ?)", [from, to]);
    model.db.run("INSERT INTO activity VALUES ('host-a', 'session-a', ?, 3)", [from + 60_000]);
    const values: Record<string, string> = {
      issue: "DEMO-1",
      host: "host-a",
      session: "session-a",
      generation,
      role: "worker",
      repository: "owner/name",
      repo: "owner/name",
      number: "1",
      section: checkinSections[0],
    };
    const routes = registry.routes({ model, sources: createSources({}, store) });
    const handle = createHandler(routes);
    const answers: Answer[] = [];
    for (const route of routes) {
      const method = route.method ?? "GET";
      const ask = async (selection: Record<string, string>) => {
        const query = new URLSearchParams(route.usesSelection === false ? {} : selection);
        for (const { name } of route.parameters ?? []) {
          const value = values[name];
          if (value !== undefined) query.set(name, value);
        }
        current = `${method} ${route.path}`;
        return handle(
          new Request(`http://localhost${route.path}?${query}`, {
            method,
            headers: { ...headers, "Content-Type": "application/json" },
            body:
              method === "GET"
                ? undefined
                : JSON.stringify(
                    route.requestSchema?.safeParse(beforeChangeCase).success ? beforeChangeCase : {}
                  ),
          })
        );
      };
      const window = { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
      let response = await ask({ root: "DEMO-1", ...window });
      if (response.status === 400) {
        const { error } = await response.clone().json();
        if (error?.code === "experiment_scope")
          response = await ask({ experiment: "observed-trial", ...window });
      }
      answers.push({
        route: current,
        status: response.status,
        read: reads.has(current),
        declared: route.readsStore === true,
      });
    }
    return answers;
  } finally {
    model.close();
  }
}

test("the routes that read the transcript store are the routes that declare readsStore", async () => {
  const answers = await observe();
  expect(answers.length).toBeGreaterThan(20);
  expect(answers.filter(({ status }) => status === 200).length).toBeGreaterThan(5);
  expect(answers.filter(({ read }) => read).length).toBeGreaterThan(0);
  expect(
    answers
      .filter(({ read, declared }) => read !== declared)
      .map(({ route, read }) =>
        read
          ? `${route} reads the store and does not declare readsStore`
          : `${route} declares readsStore and read no store`
      )
  ).toEqual([]);
});
