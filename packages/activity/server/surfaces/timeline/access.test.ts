import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { accessUnverified, pageSize } from "../../../shared/contract";
import { markersSchema } from "../../../shared/timeline";
import { accessDenied } from "../../access";
import { createHandler, routeRunner } from "../../http";
import { openModel } from "../../model";
import {
  holdIssueTimelineVisibility,
  restoreIssueTimelineVisibility,
} from "../../model/issue-timeline";
import type { Sources } from "../../sources/types";
import { migrations, routes } from "./index";

const directory = temporaryDirectories("activity-timeline-access", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
const from = Date.parse("2025-01-01T00:00:00Z");
const to = from + 120_000;
const issueA = { key: "MAPLE-1", project: "MAPLE", title: null, status: null, ancestors: [] };
const issueB = { key: "CEDAR-1", project: "CEDAR", title: null, status: null, ancestors: [] };

function sources(withdrawn = false): Sources {
  const issues = withdrawn ? [issueB] : [issueA, issueB];
  return {
    async visibleProjects() {
      return issues.map(({ key, project }) => ({ issueKey: key, project }));
    },
    async *issues() {
      yield* issues;
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {
      for (const issue of issues)
        for (let n = 1; n <= pageSize + 1; n++)
          yield {
            id: `${issue.key}-comment-${n}`,
            issueKey: issue.key,
            kind: "comment.created",
            at: from + n,
            label: `Fixture comment ${n}`,
            href: null,
          };
    },
    async issueTimeline() {
      if (withdrawn) return null;
      return {
        base: null,
        checkpoint: { cursor: "initial", visibilityGeneration: "initial", observedAt: to },
        replacements: [],
      };
    },
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

test("a known project withdrawal refuses fresh and continued marker reads across restart", async () => {
  const path = join(directory("withdrawal"), "model.sqlite");
  let model = openModel(path, migrations);
  const signal = new AbortController().signal;
  const cut = { from, to, observedAt: to, clockBoundMs: 0 };
  try {
    const { id } = await model.refresh(sources(), cut, signal);
    const request = (issue: string, cursor?: string) => {
      const params = new URLSearchParams({
        root: issue,
        issue,
        from: new Date(from).toISOString(),
        to: new Date(to).toISOString(),
        generation: id,
        ...(cursor !== undefined ? { cursor } : {}),
      });
      return new Request(`http://127.0.0.1/api/timeline/markers?${params}`, {
        headers: { "Tailscale-User-Login": "reader@example.test" },
      });
    };
    let handle = createHandler(routes({ model, sources: sources() }));
    const firstA = markersSchema.parse(await (await handle(request(issueA.key))).json());
    const firstB = markersSchema.parse(await (await handle(request(issueB.key))).json());
    const cursorA = firstA.markers.next ?? expect.unreachable();
    const cursorB = firstB.markers.next ?? expect.unreachable();
    const keptB = markersSchema.parse(await (await handle(request(issueB.key, cursorB))).json());
    expect(keptB.markers.rows).toHaveLength(1);
    await expect(model.refresh(sources(true), cut, signal)).rejects.toThrow(/visibility receipt/i);
    const check = async () => {
      for (const cursor of [undefined, cursorA]) {
        const denied = await handle(request(issueA.key, cursor));
        expect(denied.status).toBe(403);
        expect(denied.headers.get("Cache-Control")).toBe("no-store");
        expect(await denied.json()).toEqual({
          error: { code: "access_denied", message: "Current access could not be verified." },
        });
      }
      const other = await handle(request(issueB.key, cursorB));
      expect(other.status).toBe(200);
      expect(markersSchema.parse(await other.json()).markers).toEqual(keptB.markers);
    };
    await check();
    model.close();
    model = openModel(path, migrations);
    handle = createHandler(routes({ model, sources: sources(true) }));
    await check();
  } finally {
    model.close();
  }
});

test("withdrawal of a marker's former project refuses the page until restoration", async () => {
  const model = openModel(":memory:", migrations);
  const data = {
    ...sources(),
    async issueTimeline() {
      return {
        base: null,
        checkpoint: { cursor: "initial", visibilityGeneration: "initial", observedAt: to },
        replacements: [
          {
            project: issueB.project,
            issueKey: issueA.key,
            version: "former",
            marks: [
              {
                id: "stage-former",
                kind: "stage.entered",
                at: from,
                label: "Former project stage",
                href: null,
              },
            ],
          },
        ],
      };
    },
  } satisfies Sources;
  try {
    const { id } = await model.refresh(
      data,
      { from, to, observedAt: to },
      new AbortController().signal
    );
    const handle = createHandler(routes({ model, sources: data }));
    const query = (cursor?: string) =>
      handle(
        new Request(
          `http://127.0.0.1/api/timeline/markers?${new URLSearchParams({
            root: issueA.key,
            issue: issueA.key,
            generation: id,
            ...(cursor && { cursor }),
          })}`,
          { headers: { "Tailscale-User-Login": "reader@example.test" } }
        )
      );
    const initial = markersSchema.parse(await (await query()).json());
    expect(initial.markers.rows.map(({ id }) => id)).toContain("stage-former");
    const cursor = initial.markers.next ?? expect.unreachable();
    holdIssueTimelineVisibility(model.db, id, [issueB.project]);
    for (const token of [undefined, cursor]) {
      const denied = await query(token);
      expect(denied.status).toBe(403);
      expect(await denied.json()).toEqual({
        error: { code: "access_denied", message: "Current access could not be verified." },
      });
    }
    restoreIssueTimelineVisibility(model.db, [issueB.project]);
    const stale = await query(cursor);
    expect(stale.status).toBe(409);
    expect(await stale.json()).toMatchObject({ error: { code: "stale_generation" } });
    expect((await query()).status).toBe(200);
  } finally {
    model.close();
  }
});

test.each([200, 409])(
  "stock marker replies recheck denial after a worker returns %i",
  async (status) => {
    const model = openModel(":memory:", migrations);
    try {
      const signal = new AbortController().signal;
      const { id } = await model.refresh(sources(), { from, to, observedAt: to }, signal);
      const worker = routeRunner(routes({ model, sources: sources() }));
      let revision = "initial";
      let held = false;
      const serve = createHandler(
        {
          operations: worker.operations,
          async run(...args) {
            const result = await worker.run(...args);
            expect(result.status).toBe(status);
            revision = "withdrawn";
            held = true;
            return result;
          },
        },
        {
          timelineAccessRevision() {
            if (held) throw accessDenied();
            return revision;
          },
        }
      );
      const search = new URLSearchParams({
        root: issueA.key,
        issue: issueA.key,
        generation: status === 200 ? id : "earlier-generation",
      });
      const response = await serve(
        new Request(`http://127.0.0.1/api/timeline/markers?${search}`, {
          headers: { "Tailscale-User-Login": "reader@example.test" },
        })
      );
      expect(response.status).toBe(403);
      expect(await response.json()).toEqual({
        error: { code: "access_denied", message: "Current access could not be verified." },
      });
    } finally {
      model.close();
    }
  }
);

test("the server rechecks configured Timeline grants and binds continuations to their revision", async () => {
  const model = openModel(":memory:", migrations);
  const signal = new AbortController().signal;
  try {
    const { id } = await model.refresh(sources(), { from, to, observedAt: to }, signal);
    let allowedRevision: string | null = "original-grant";
    let unavailable = false;
    let denyAfterRead = false;
    let checked = 0;
    const options = {
      async currentGrant({ caller, issue }: { caller: string; issue?: string }) {
        expect(caller).toBe("reader@example.test");
        if (issue === issueB.key) return "other-grant";
        expect(issue).toBe(issueA.key);
        if (unavailable) throw new Error("Fixture grant authority did not answer.");
        if (denyAfterRead && ++checked === 2) return null;
        return allowedRevision;
      },
    };
    const handle = createHandler(routes({ model, sources: sources() }), options);
    const query = (issue: string, cursor?: string) => {
      const params = new URLSearchParams({
        root: issue,
        issue,
        from: new Date(from).toISOString(),
        to: new Date(to).toISOString(),
        generation: id,
        ...(cursor ? { cursor } : {}),
      });
      return handle(
        new Request(`http://127.0.0.1/api/timeline/markers?${params}`, {
          headers: {
            "Tailscale-User-Login": "reader@example.test",
            "Activity-Internal-Grant-Revision": "forged",
          },
        })
      );
    };
    const initial = markersSchema.parse(await (await query(issueA.key)).json());
    const old = initial.markers.next ?? expect.unreachable();
    const other = markersSchema.parse(await (await query(issueB.key)).json());
    allowedRevision = null;
    for (const cursor of [undefined, old]) {
      const blocked = await query(issueA.key, cursor);
      expect(blocked.status).toBe(403);
      expect(await blocked.json()).toEqual({
        error: { code: "access_denied", message: "Current access could not be verified." },
      });
    }
    expect(markersSchema.parse(await (await query(issueB.key)).json()).markers).toEqual(
      other.markers
    );
    allowedRevision = "new-grant";
    const stale = await query(issueA.key, old);
    expect(stale.status).toBe(409);
    expect(await stale.json()).toMatchObject({ error: { code: "stale_generation" } });
    expect((await query(issueA.key)).status).toBe(200);
    unavailable = true;
    const unknown = await query(issueA.key);
    expect(unknown.status).toBe(503);
    expect(await unknown.json()).toMatchObject({ error: { code: accessUnverified } });
    unavailable = false;
    denyAfterRead = true;
    const raced = await query(issueA.key);
    expect(checked).toBe(2);
    expect(raced.status).toBe(403);
    expect(await raced.json()).toMatchObject({ error: { code: "access_denied" } });
  } finally {
    model.close();
  }
});

test("a Timeline grant provider that does not answer returns access_unverified", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const pending = Promise.withResolvers<string | null>();
    const handle = createHandler(routes({ model, sources: sources() }), {
      deadlineMs: 40,
      currentGrant: () => pending.promise,
    });
    const response = await handle(
      new Request(`http://127.0.0.1/api/timeline/markers?issue=${issueA.key}&root=${issueA.key}`, {
        headers: { "Tailscale-User-Login": "reader@example.test" },
      })
    );
    expect(response.status).toBe(503);
    expect(await response.json()).toEqual({
      error: { code: accessUnverified, message: "Current access could not be verified." },
    });
  } finally {
    model.close();
  }
});

test("Timeline keeps experiment marker requests unavailable with access checks installed", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const handle = createHandler(routes({ model, sources: sources() }), {
      currentGrant: async () => expect.unreachable(),
      timelineAccessRevision: () => expect.unreachable(),
    });
    const response = await handle(
      new Request("http://127.0.0.1/api/timeline/markers?experiment=example-run", {
        headers: { "Tailscale-User-Login": "reader@example.test" },
      })
    );
    expect(response.status).toBe(404);
    expect(await response.json()).toMatchObject({ error: { code: "markers_unavailable" } });
  } finally {
    model.close();
  }
});
