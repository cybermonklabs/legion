import { expect, test } from "bun:test";
import { type AskInput, type AskJob, askJobSchema } from "../../../shared/ask";
import { errorSchema } from "../../../shared/contract";
import { callerHeader, createHandler } from "../../http";
import { openModel } from "../../model";
import { issueTimelineReplayVisibility } from "../../model/issue-timeline";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import type {
  MainRouteDependencies,
  SurfaceChild,
  SurfaceDependencies,
} from "../../surface-modules";
import { mainRoutes } from "./index";
import { answer, failureCode, type RunMessage, runJob } from "./job";
import { createQuery, runQuery } from "./query";

const time = Date.parse("2025-02-14T00:00:00.000Z");
const base = "http://localhost/api/ask";
const selection = "root=DEMO-1&related=NEXT-2&from=2025-02-13T00:00:00Z&to=2025-02-14T00:00:00Z";
const window = { from: "2025-02-13T00:00:00.000Z", to: "2025-02-14T00:00:00.000Z" };
const alice = "alice@example.com";
const bob = "bob@example.com";
const json = "application/json";

function request(path: string, caller: string, body?: object, contentType = json) {
  return new Request(`${base}${path}`, {
    method: body ? "POST" : "GET",
    headers: { [callerHeader]: caller, "Content-Type": contentType },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

async function readModel() {
  const model = openModel(":memory:");
  const issue = (key: string, project: string, ancestors: string[] = []) => ({
    key,
    title: key,
    status: "in_progress",
    project,
    ancestors,
  });
  const sources: Sources = {
    async *issues() {
      yield issue("DEMO-1", "DEMO");
      yield issue("NEXT-2", "NEXT");
      yield issue("NEXT-3", "NEXT", ["NEXT-2"]);
      yield issue("OTHER-4", "OTHER");
    },
    async *memberships() {},
    async *activity() {},
    async transcript() {
      return [];
    },
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
  };
  await model.refresh(sources, { from: time - 86_400_000, to: time }, new AbortController().signal);
  return model;
}

type Child = SurfaceChild & {
  killed: boolean;
  rss: number;
  message?: RunMessage;
};

/** Runs the Ask child process in this process, so a test can see what each side sent. */
async function service(
  query: typeof runQuery,
  store: StoreReader = async function* () {},
  beforeReplay?: () => Promise<void>
) {
  const model = await readModel();
  const childDeps: SurfaceDependencies = { model, sources: createSources({}, store), store };
  const children: Child[] = [];
  const spawnSurface: MainRouteDependencies["spawnSurface"] = (name, receive) => {
    expect(name).toBe("ask");
    const exited = Promise.withResolvers<number>();
    let handler: (message: unknown) => void = () => undefined;
    const child: Child = {
      pid: children.length + 1,
      exited: exited.promise,
      killed: false,
      rss: 100_000_000,
      residentBytes: () => child.rss,
      send(message) {
        child.message = message as RunMessage;
        queueMicrotask(() => handler(message));
      },
      kill() {
        child.killed = true;
        exited.resolve(137);
      },
    };
    children.push(child);
    void runJob(
      childDeps,
      {
        send: (message) => {
          queueMicrotask(async () => {
            if (
              message &&
              typeof message === "object" &&
              "type" in message &&
              message.type === "replayed"
            )
              await beforeReplay?.();
            if (!child.killed) receive(message);
          });
        },
        receive: (next) => {
          handler = next;
        },
      },
      query
    );
    return child;
  };
  const handle = createHandler(
    mainRoutes({
      spawnSurface,
      issueTimelineVisibility: (projects, saved) =>
        issueTimelineReplayVisibility(model.db, projects, saved),
    })
  );
  return { handle, children, model };
}

async function status(handle: (request: Request) => Promise<Response>, id: string) {
  return askJobSchema.parse(await (await handle(request(`/status?id=${id}`, alice))).json());
}

async function settle(handle: (request: Request) => Promise<Response>, id: string) {
  let job: AskJob = await status(handle, id);
  for (
    let reads = 0;
    reads < 50 && (job.status === "planning" || job.status === "reading");
    reads++
  ) {
    await Promise.resolve();
    job = await status(handle, id);
  }
  return job;
}

const issueEventsSelection = selection.replace("NEXT-2", "OPEN-1");
const demoEventsQuestion = "Which events were recorded for DEMO-1?";
const openEventsQuestion = "Which events were recorded for OPEN-1?";
const mixedEventCountQuestion = "How many issue events were recorded in this selection?";
const demoEvent = {
  id: "stage-demo-review",
  label: "DEMO review",
  href: "https://issues.example.test/DEMO-1",
};
const openEvent = { id: "stage-open-review", label: "OPEN review", href: null };
const formerEvent = {
  id: "pull-example/former-7-opened",
  label: "FORMER pull opened",
  href: "https://github.com/example/former/pull/7",
};
const answerRoutes = ["status", "cancel", "previous"] as const;
type AnswerRoute = (typeof answerRoutes)[number];
type EventEvidence = Record<string, string | number | null>;

async function issueEventsService({
  withdrawProject = "DEMO",
  recordInitialWitness = true,
  demoLabel = demoEvent.label,
  includeFormerPull = true,
  onRows,
  beforeReplay,
}: {
  withdrawProject?: "DEMO" | "FORMER" | "OPEN";
  recordInitialWitness?: boolean;
  demoLabel?: string;
  includeFormerPull?: boolean;
  onRows?: (rows: EventEvidence[]) => Promise<void>;
  beforeReplay?: () => Promise<void>;
} = {}) {
  const query = createQuery({
    complete: async (_prompt, input) => {
      const { rows, question }: { rows?: EventEvidence[]; question: string } = JSON.parse(input);
      if (rows) {
        await onRows?.(rows);
        const text = rows
          .map(({ label, n }) => (typeof n === "number" ? `Recorded events: ${n}.` : label))
          .join(", ");
        return { text: text || "No recorded events." };
      }
      return {
        reports: "other",
        sql:
          question === mixedEventCountQuestion
            ? "SELECT count(*) AS n FROM issue_events"
            : "SELECT id, label, href FROM issue_events ORDER BY id",
      };
    },
  });
  const { handle, children, model } = await service(query, undefined, beforeReplay);
  const observedAt = model.current()?.observedAt ?? time;
  const cut = { from: time - 86_400_000, to: time, observedAt, previous: null };
  const nextCut = { ...cut, observedAt: observedAt + 1 };
  const signal = new AbortController().signal;
  const moved = withdrawProject === "FORMER";
  const witnesses = [
    { project: "DEMO", issueKey: "DEMO-2" },
    { project: "OPEN", issueKey: "OPEN-1" },
    ...(moved ? [{ project: "FORMER", issueKey: "FORMER-1" }] : []),
  ];
  let withdrawn = false;
  let witnessRecorded = recordInitialWitness;
  let formerPullVisible = includeFormerPull;
  let demoProject = "DEMO";
  let demoOrigin: string | undefined;
  let demoEventVisible = true;
  let pauseIssues: (() => Promise<void>) | undefined;
  const data = {
    async *issues() {
      await pauseIssues?.();
      for (const { project, issueKey } of [
        { project: demoProject, issueKey: "DEMO-1" },
        ...witnesses,
      ])
        yield { key: issueKey, project, title: issueKey, status: null, ancestors: [] };
    },
    async visibleProjects() {
      return witnesses.filter(
        ({ project }) => project !== withdrawProject || (witnessRecorded && !withdrawn)
      );
    },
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
    async issueTimeline({ observedAt }) {
      if (observedAt === undefined) throw new Error("The fixture needs the requested observation.");
      return {
        base: null,
        checkpoint: { cursor: `events-${observedAt}`, visibilityGeneration: "public", observedAt },
        replacements: [
          {
            project: demoOrigin ?? demoProject,
            issueKey: "DEMO-1",
            version: "demo",
            marks: demoEventVisible
              ? [{ ...demoEvent, label: demoLabel, at: time - 1000, kind: "stage.review" }]
              : [],
          },
          {
            project: "OPEN",
            issueKey: "OPEN-1",
            version: "open",
            marks: [{ ...openEvent, at: time - 1000, kind: "stage.review" }],
          },
          ...(moved && formerPullVisible
            ? [
                {
                  project: "FORMER",
                  issueKey: "DEMO-1",
                  version: "former",
                  marks: [{ ...formerEvent, at: time - 2000, kind: "pull.opened" }],
                },
              ]
            : []),
        ],
      };
    },
  } satisfies Sources;
  await model.refresh(data, cut, signal);

  function replay(id: string, route: AnswerRoute = "status", question = demoEventsQuestion) {
    if (route === "status") return handle(request(`/status?id=${id}`, alice));
    if (route === "cancel") return handle(request(`/cancel?id=${id}`, alice, {}));
    return handle(
      request(`?${issueEventsSelection}`, alice, { question, mode: "exploratory", previous: id })
    );
  }

  async function start(question: string, options: Pick<AskInput, "mode" | "previous"> = {}) {
    const previousChild = children.at(-1);
    const response = await handle(
      request(`?${issueEventsSelection}`, alice, { question, mode: "exploratory", ...options })
    );
    expect(response.status).toBe(200);
    const { id } = askJobSchema.parse(await response.json());
    const child = children.at(-1);
    if (!child || child === previousChild) throw new Error("Ask did not start a child.");
    return { id, exited: child.exited };
  }

  async function completed(question: string, options?: Pick<AskInput, "mode" | "previous">) {
    const { id, exited } = await start(question, options);
    await exited;
    return readAskJob(await replay(id));
  }

  async function withdraw(check?: () => Promise<void>) {
    const before = model.current()?.id;
    const reading = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    withdrawn = true;
    pauseIssues = async () => {
      reading.resolve();
      await release.promise;
      throw new Error("Planted issue read refusal.");
    };
    const refresh = model.refresh(data, nextCut, signal);
    try {
      await Promise.race([reading.promise, refresh]);
      await check?.();
    } finally {
      release.resolve();
      pauseIssues = undefined;
      await expect(refresh).rejects.toThrow("reading issues");
    }
    expect(model.current()?.id).toBe(before);
  }

  async function refuseReceipt(kind: "missing" | "stale") {
    const before = model.current()?.id;
    await expect(
      model.refresh(
        {
          ...data,
          async issueTimeline() {
            if (kind === "missing") return null;
            const answer = await data.issueTimeline(cut);
            return {
              ...answer,
              checkpoint: { ...answer.checkpoint, visibilityGeneration: "other-revision" },
            };
          },
        },
        nextCut,
        signal
      )
    ).rejects.toThrow("visibility receipt");
    expect(model.current()?.id).toBe(before);
  }

  return {
    children,
    handle,
    completed,
    model,
    replay,
    start,
    withdraw,
    refuseReceipt,
    moveDemoToOpen() {
      demoProject = "OPEN";
    },
    publishDemoFromFormer() {
      demoOrigin = "FORMER";
    },
    publishDemoFromOriginal() {
      demoOrigin = undefined;
    },
    omitDemoEvent() {
      demoEventVisible = false;
    },
    omitFormerPull() {
      formerPullVisible = false;
    },
    returnWitness(issueKey?: string) {
      withdrawn = false;
      witnessRecorded = true;
      if (issueKey) {
        const witness = witnesses.find(({ project }) => project === withdrawProject);
        if (!witness) throw new Error("The fixture needs a project witness to replace.");
        witness.issueKey = issueKey;
      }
    },
    publish(keepWitnesses = true) {
      const { visibleProjects: _visibleProjects, ...withoutWitnesses } = data;
      return model.refresh(keepWitnesses ? data : withoutWitnesses, nextCut, signal);
    },
  };
}

async function readAskJob(response: Response) {
  expect(response.status).toBe(200);
  return askJobSchema.parse(await response.json());
}

function expectEventAnswer(job: AskJob, rows: readonly EventEvidence[], text: string) {
  if (job.status !== "complete")
    throw new Error(`Expected a complete issue-events answer, got ${JSON.stringify(job)}.`);
  expect(job.answer.text).toBe(text);
  expect(job.answer.queries.at(-1)?.rows).toEqual([...rows]);
  return job.answer;
}

async function expectUnknownEvents(response: Response, code = "source_unavailable") {
  expect(response.status).toBe(code === "source_unavailable" ? 503 : 409);
  const body = await response.text();
  const { error } = errorSchema.parse(JSON.parse(body));
  expect(error.code).toBe(code);
  expect(error.message).toMatch(/visibility/i);
  expect(error.message).toMatch(/unknown/i);
  if (code !== "source_unavailable") expect(error.message).toMatch(/ask again/i);
  for (const event of [demoEvent, formerEvent]) {
    expect(body).not.toContain(event.id);
    expect(body).not.toContain(event.label);
    expect(body).not.toContain(event.href);
  }
  expect(body).not.toContain("Recorded events:");
}

test.each([...answerRoutes, "fresh"] as const)(
  "issue events keep OPEN readable via %s while DEMO withdrawal is observed",
  async (route) => {
    const fixture = await issueEventsService();
    try {
      const open = await fixture.completed(openEventsQuestion);
      const saved = expectEventAnswer(open, [openEvent], "OPEN review");
      await fixture.withdraw(async () => {
        const current =
          route === "fresh"
            ? await fixture.completed(openEventsQuestion)
            : route === "previous"
              ? await fixture.completed(openEventsQuestion, { previous: open.id })
              : await readAskJob(await fixture.replay(open.id, route));
        const shown = expectEventAnswer(current, [openEvent], "OPEN review");
        expect(shown.receipt.coverage).not.toContainEqual(
          expect.objectContaining({ code: "visibility_proof_lost" })
        );
        if (route === "status" || route === "cancel") expect(shown).toEqual(saved);
      });
      const after = await readAskJob(await fixture.replay(open.id));
      expect(expectEventAnswer(after, [openEvent], "OPEN review")).toEqual(saved);
    } finally {
      fixture.model.close();
    }
  }
);

test.each(
  answerRoutes.flatMap((route) => [
    ["DEMO", route, demoEventsQuestion, [demoEvent], "DEMO review"] as const,
    ["mixed count", route, mixedEventCountQuestion, [{ n: 2 }], "Recorded events: 2."] as const,
  ])
)("issue events withhold a saved %s answer via %s", async (_scope, route, question, rows, text) => {
  const fixture = await issueEventsService();
  try {
    const saved = await fixture.completed(question);
    expectEventAnswer(saved, rows, text);
    await fixture.withdraw(async () => {
      await expectUnknownEvents(await fixture.replay(saved.id, route, question));
    });
  } finally {
    fixture.model.close();
  }
});

test.each(["missing", "stale"] as const)(
  "issue events keep exact saved answers when a later receipt is %s",
  async (kind) => {
    const fixture = await issueEventsService();
    try {
      const demo = await fixture.completed(demoEventsQuestion);
      const open = await fixture.completed(openEventsQuestion);
      expectEventAnswer(demo, [demoEvent], "DEMO review");
      expectEventAnswer(open, [openEvent], "OPEN review");
      await fixture.publish();
      for (const job of [demo, open])
        expect(await readAskJob(await fixture.replay(job.id))).toEqual(job);
      await fixture.refuseReceipt(kind);
      for (const job of [demo, open])
        expect(await readAskJob(await fixture.replay(job.id))).toEqual(job);
    } finally {
      fixture.model.close();
    }
  }
);

test("issue events refuse a fresh DEMO read while an unrelated issue count stays complete", async () => {
  const fixture = await issueEventsService();
  try {
    const count = await fixture.completed("How many issues are in scope?", { mode: "scoped" });
    expect(count.status).toBe("complete");
    await fixture.withdraw();
    expect(await readAskJob(await fixture.replay(count.id))).toEqual(count);
    const fresh = await fixture.completed(demoEventsQuestion);
    expect(fresh).toMatchObject({ status: "failed", error: { code: "source_unavailable" } });
    expect(fresh).not.toHaveProperty("answer");
  } finally {
    fixture.model.close();
  }
});

test.each([...answerRoutes])(
  "issue events withhold a late DEMO completion via %s",
  async (route) => {
    const copied = Promise.withResolvers<EventEvidence[]>();
    const release = Promise.withResolvers<void>();
    const fixture = await issueEventsService({
      async onRows(rows) {
        copied.resolve(rows);
        await release.promise;
      },
    });
    try {
      const job = await fixture.start(demoEventsQuestion);
      try {
        expect(await Promise.race([copied.promise, job.exited])).toEqual([demoEvent]);
        await fixture.withdraw(async () => {
          release.resolve();
          await job.exited;
          await expectUnknownEvents(await fixture.replay(job.id, route));
        });
      } finally {
        release.resolve();
        await job.exited;
      }
    } finally {
      fixture.model.close();
    }
  }
);

test.each(["refused", "identical", "changed"] as const)(
  "issue events revalidate a saved Ask answer after %s restoration",
  async (restoration) => {
    const fixture = await issueEventsService();
    try {
      const readDuringHold = await fixture.completed(demoEventsQuestion);
      const untouched = await fixture.completed(demoEventsQuestion);
      const mixed = await fixture.completed(mixedEventCountQuestion);
      const open = await fixture.completed(openEventsQuestion);
      for (const job of [readDuringHold, untouched])
        expectEventAnswer(job, [demoEvent], "DEMO review");
      expectEventAnswer(mixed, [{ n: 2 }], "Recorded events: 2.");
      const openAnswer = expectEventAnswer(open, [openEvent], "OPEN review");

      await fixture.withdraw();
      await expectUnknownEvents(await fixture.replay(readDuringHold.id));
      fixture.returnWitness();
      await fixture.refuseReceipt("missing");
      for (const job of [readDuringHold, untouched, mixed])
        await expectUnknownEvents(await fixture.replay(job.id));
      if (restoration !== "refused") {
        fixture.returnWitness(restoration === "changed" ? "DEMO-3" : undefined);
        const held = fixture.model.current()?.id;
        const restored = await fixture.publish();
        expect(restored.id).not.toBe(held);
        expectEventAnswer(await fixture.completed(demoEventsQuestion), [demoEvent], "DEMO review");
      }
      for (const [job, question] of [
        [readDuringHold, demoEventsQuestion],
        [untouched, demoEventsQuestion],
        [mixed, mixedEventCountQuestion],
      ] as const) {
        if (restoration === "identical") {
          for (const route of ["status", "cancel"] as const)
            expect(await readAskJob(await fixture.replay(job.id, route))).toEqual(job);
          const followed = await fixture.completed(question, { previous: job.id });
          if (job.status !== "complete") throw new Error("The fixture needs a saved answer.");
          expect(followed).toMatchObject({
            status: "complete",
            answer: { text: job.answer.text, queries: job.answer.queries },
          });
        } else if (restoration === "changed") {
          for (const route of answerRoutes)
            await expectUnknownEvents(
              await fixture.replay(job.id, route, question),
              "answer_visibility_unverified"
            );
        }
      }
      expect(await readAskJob(await fixture.replay(open.id))).toMatchObject({
        status: "complete",
        answer: openAnswer,
      });
    } finally {
      fixture.model.close();
    }
  }
);

test("issue events refuse replay after restoration when the original witness was not recorded", async () => {
  const fixture = await issueEventsService({ recordInitialWitness: false });
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    expectEventAnswer(saved, [demoEvent], "DEMO review");
    fixture.returnWitness();
    await fixture.publish();
    await fixture.withdraw();
    await expectUnknownEvents(await fixture.replay(saved.id));
    fixture.returnWitness();
    await fixture.publish();
    expectEventAnswer(await fixture.completed(demoEventsQuestion), [demoEvent], "DEMO review");
    await expectUnknownEvents(await fixture.replay(saved.id), "answer_visibility_unverified");
  } finally {
    fixture.model.close();
  }
});

test("issue events refuse replay after restoration with no current witness", async () => {
  const fixture = await issueEventsService();
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    expectEventAnswer(saved, [demoEvent], "DEMO review");
    await fixture.withdraw();
    await expectUnknownEvents(await fixture.replay(saved.id));
    fixture.returnWitness();
    await fixture.publish(false);
    expectEventAnswer(await fixture.completed(demoEventsQuestion), [demoEvent], "DEMO review");
    await expectUnknownEvents(await fixture.replay(saved.id), "answer_visibility_unverified");
  } finally {
    fixture.model.close();
  }
});

test.each(["DEMO", "OPEN"] as const)(
  "issue events scope a FORMER-origin withdrawal for the saved %s answer",
  async (project) => {
    const fixture = await issueEventsService({ withdrawProject: "FORMER" });
    try {
      const demo = await fixture.completed(demoEventsQuestion);
      const open = await fixture.completed(openEventsQuestion);
      expectEventAnswer(demo, [formerEvent, demoEvent], "FORMER pull opened, DEMO review");
      const openAnswer = expectEventAnswer(open, [openEvent], "OPEN review");
      await fixture.withdraw(async () => {
        if (project === "DEMO") await expectUnknownEvents(await fixture.replay(demo.id));
        else
          expect(await readAskJob(await fixture.replay(open.id))).toMatchObject({
            status: "complete",
            answer: openAnswer,
          });
      });
    } finally {
      fixture.model.close();
    }
  }
);

test.each(["identical", "changed witness", "missing pull"] as const)(
  "issue events revalidate moved-issue evidence after %s restoration",
  async (restoration) => {
    const fixture = await issueEventsService({ withdrawProject: "FORMER" });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      const rows = [formerEvent, demoEvent];
      const text = "FORMER pull opened, DEMO review";
      expectEventAnswer(saved, rows, text);
      await fixture.withdraw();
      await expectUnknownEvents(await fixture.replay(saved.id));
      fixture.returnWitness(restoration === "changed witness" ? "FORMER-2" : undefined);
      if (restoration === "missing pull") fixture.omitFormerPull();
      await fixture.publish();
      const fresh = await fixture.completed(demoEventsQuestion);
      if (restoration === "missing pull") expectEventAnswer(fresh, [demoEvent], "DEMO review");
      else expectEventAnswer(fresh, rows, text);
      const replay = await fixture.replay(saved.id);
      if (restoration === "identical") expect(await readAskJob(replay)).toEqual(saved);
      else await expectUnknownEvents(replay, "answer_visibility_unverified");
    } finally {
      fixture.model.close();
    }
  }
);

test("saved Ask replay checks a hold on the current project of a copied issue", async () => {
  const fixture = await issueEventsService({ withdrawProject: "OPEN" });
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    expectEventAnswer(saved, [demoEvent], "DEMO review");
    fixture.moveDemoToOpen();
    await fixture.publish();
    expect(
      fixture.model.db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()
    ).toEqual({ project: "OPEN" });
    expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
    await fixture.withdraw(async () => {
      expect(
        fixture.model.db.query("SELECT id FROM visible_markers WHERE issue_key = 'DEMO-1'").all()
      ).toEqual([]);
      for (const route of answerRoutes)
        await expectUnknownEvents(await fixture.replay(saved.id, route));
    });
    fixture.returnWitness();
    await fixture.publish();
    expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
  } finally {
    fixture.model.close();
  }
});

test.each(["identical", "missing mark"] as const)(
  "saved Ask replay checks a copied mark's new certified origin after %s restoration",
  async (restoration) => {
    const fixture = await issueEventsService({
      withdrawProject: "FORMER",
      includeFormerPull: false,
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      expectEventAnswer(saved, [demoEvent], "DEMO review");
      fixture.publishDemoFromFormer();
      await fixture.publish();
      expect(
        fixture.model.db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()
      ).toEqual({ project: "DEMO" });
      expect(
        fixture.model.db
          .query("SELECT project FROM issue_timeline_marker_projects WHERE id = ?")
          .all(demoEvent.id)
      ).toEqual([{ project: "FORMER" }]);
      expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
      await fixture.withdraw(async () => {
        expect(
          fixture.model.db.query("SELECT id FROM visible_markers WHERE issue_key = 'DEMO-1'").all()
        ).toEqual([]);
        for (const route of answerRoutes)
          await expectUnknownEvents(await fixture.replay(saved.id, route));
      });
      fixture.returnWitness();
      if (restoration === "missing mark") {
        fixture.publishDemoFromOriginal();
        fixture.omitDemoEvent();
      }
      await fixture.publish();
      const replay = await fixture.replay(saved.id);
      if (restoration === "identical") expect(await readAskJob(replay)).toEqual(saved);
      else await expectUnknownEvents(replay, "answer_visibility_unverified");
    } finally {
      fixture.model.close();
    }
  }
);

test("saved Ask replay retains complete evidence for an aggregate with large inputs", async () => {
  const label = "x".repeat(1_000_001);
  const fixture = await issueEventsService({ demoLabel: label });
  try {
    expect(
      fixture.model.db
        .query("SELECT length(label) AS bytes FROM markers WHERE id = ?")
        .get(demoEvent.id)
    ).toEqual({ bytes: 1_000_001 });
    const saved = await fixture.completed(mixedEventCountQuestion);
    expectEventAnswer(saved, [{ n: 2 }], "Recorded events: 2.");
    await fixture.withdraw();
    await expectUnknownEvents(await fixture.replay(saved.id));
    fixture.returnWitness();
    await fixture.publish();
    expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
    fixture.omitDemoEvent();
    await fixture.publish();
    expectEventAnswer(
      await fixture.completed(mixedEventCountQuestion),
      [{ n: 1 }],
      "Recorded events: 1."
    );
    await expectUnknownEvents(await fixture.replay(saved.id), "answer_visibility_unverified");
  } finally {
    fixture.model.close();
  }
});

test("a verified replay checks for a hold published while the verification was running", async () => {
  const checked = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const fixture = await issueEventsService({
    async beforeReplay() {
      checked.resolve();
      await release.promise;
    },
  });
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    await fixture.withdraw();
    fixture.returnWitness();
    await fixture.publish();
    const replay = fixture.replay(saved.id);
    await checked.promise;
    await fixture.withdraw(async () => {
      release.resolve();
      await expectUnknownEvents(await replay);
    });
  } finally {
    release.resolve();
    fixture.model.close();
  }
});

test("aborting a replay kills its child and leaves the saved answer available", async () => {
  const checked = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const fixture = await issueEventsService({
    async beforeReplay() {
      checked.resolve();
      await release.promise;
    },
  });
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    await fixture.withdraw();
    fixture.returnWitness();
    await fixture.publish();
    const abort = new AbortController();
    const replay = fixture.handle(
      new Request(request(`/status?id=${saved.id}`, alice), { signal: abort.signal })
    );
    await checked.promise;
    const replayChild = fixture.children.at(-1);
    expect(replayChild?.killed).toBe(false);
    abort.abort();
    expect((await replay).status).toBe(499);
    expect(replayChild?.killed).toBe(true);
    release.resolve();
    expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
  } finally {
    release.resolve();
    fixture.model.close();
  }
});

const neverQuery: typeof runQuery = () => {
  throw new Error("generation must not run");
};

// Fails if POST rejects the experiment query parameter or starts the job under another scope.
test("POST starts a question over the experiment selection", async () => {
  const { handle, children, model } = await service(neverQuery);
  try {
    const started = await handle(
      request(
        `?experiment=exp-alpha&experiment=exp-beta&from=${window.from}&to=${window.to}`,
        alice,
        {
          question: "How many sessions are there?",
        }
      )
    );
    expect(started.status).toBe(200);
    const job = askJobSchema.parse(await started.json());
    expect(job.status).toBe("planning");
    expect(children).toHaveLength(1);
    expect(children[0]?.message?.selection).toEqual({
      scope: { kind: "experiments", ids: ["exp-alpha", "exp-beta"] },
      window,
    });
    await settle(handle, job.id);
  } finally {
    model.close();
  }
});

// Fails if the date inside a selected experiment ID is refused as a requested time window.
test("a selected experiment ID containing a date can be named in the question", async () => {
  const { handle, model } = await service(runQuery);
  try {
    model.db.run(
      "INSERT INTO coverage VALUES ('experiment membership', 'host-a', NULL, 'unknown', NULL, NULL)"
    );
    const response = await handle(
      request(`?experiment=exp-2025-01-01&from=${window.from}&to=${window.to}`, alice, {
        question: "Which sessions ran in experiment EXP-2025-01-01?",
      })
    );
    expect(response.status).toBe(200);
    const { id } = askJobSchema.parse(await response.json());
    expect(await settle(handle, id)).toMatchObject({
      status: "complete",
      answer: {
        kind: "verified",
        text: expect.stringContaining("exp-2025-01-01"),
        queries: [{ rows: [{ known: 0, count: 0 }] }],
      },
    });
  } finally {
    model.close();
  }
});

// Fails if the order of the same experiment IDs is treated as a different scope in a follow-up.
test("a follow-up accepts the same experiment set in another order", async () => {
  const { handle, model } = await service(runQuery);
  try {
    model.db.run(
      "INSERT INTO coverage VALUES ('experiment membership', 'host-a', NULL, 'unknown', NULL, NULL)"
    );
    const period = `from=${window.from}&to=${window.to}`;
    const first = await handle(
      request(`?experiment=exp-alpha&experiment=exp-beta&${period}`, alice, {
        question: "How many sessions are there?",
      })
    );
    expect(first.status).toBe(200);
    const { id } = askJobSchema.parse(await first.json());
    expect((await settle(handle, id)).status).toBe("complete");
    const follow = await handle(
      request(`?experiment=exp-beta&experiment=exp-alpha&${period}`, alice, {
        question: "How many sessions ran?",
        previous: id,
      })
    );
    expect(follow.status).toBe(200);
    expect((await settle(handle, askJobSchema.parse(await follow.json()).id)).status).toBe(
      "complete"
    );
  } finally {
    model.close();
  }
});

// Fails if the child skips the recorded experiment ID check for an issue selection.
test("a question about a known experiment names the scope conflict under an issue selection", async () => {
  const { handle, model } = await service(neverQuery);
  try {
    model.db.run(
      "INSERT INTO experiment_memberships VALUES ('exp-alpha', 'host-a', 'session-a', NULL, NULL, ?, ?, '[]')",
      [time - 3_600_000, time]
    );
    const response = await handle(
      request(`?${selection}`, alice, { question: "What ran on EXP-ALPHA?" })
    );
    expect(response.status).toBe(200);
    const { id } = askJobSchema.parse(await response.json());
    expect(await settle(handle, id)).toMatchObject({
      status: "failed",
      error: { code: "scope_conflict", message: expect.stringMatching(/exp-alpha.*DEMO-1/i) },
    });
  } finally {
    model.close();
  }
});

// Fails if POST starts a job for a generic experiment question under an issue selection.
test("POST refuses generic experiment wording with 409 before starting a job", async () => {
  const { handle, children, model } = await service(neverQuery);
  try {
    const result = await handle(
      request(`?${selection}`, alice, { question: "What did the experiment show?" })
    );
    expect(result.status).toBe(409);
    expect(await result.json()).toMatchObject({ error: { code: "scope_conflict" } });
    expect(children).toHaveLength(0);
  } finally {
    model.close();
  }
});

test("refuses another period or all projects with 409 before a job exists", async () => {
  const { handle, children } = await service(neverQuery);
  for (const [question, code] of [
    ["Across the fleet, count issues. Use the selected tree only.", "scope_conflict"],
    ["How many issues are in scope? Use the last 7 days.", "window_conflict"],
  ] as const) {
    const result = await handle(request(`?${selection}`, alice, { question }));
    expect(result.status).toBe(409);
    expect(await result.json()).toMatchObject({ error: { code } });
  }
  expect(children).toHaveLength(0);
});

test("fails a named project or issue outside the selection before any model call", async () => {
  const { handle } = await service(neverQuery);
  for (const question of [
    "How many issues are in the OTHER project?",
    "Investigate OTHER-4.",
    "How many issues are in scope without NEXT-3?",
  ]) {
    // The main process refuses what the words alone show; the job refuses the rest.
    const response = await handle(request(`?${selection}`, alice, { question }));
    const body = await response.json();
    const refusal =
      response.status === 409 ? body : await settle(handle, askJobSchema.parse(body).id);
    expect(refusal).toMatchObject({ error: { code: "scope_conflict" } });
  }
});

test("requires JSON so a browser cannot start or cancel Ask with a cross-origin simple request", async () => {
  const { handle } = await service(neverQuery);
  const start = await handle(
    request(`?${selection}`, alice, { question: "How many issues are in scope?" }, "text/plain")
  );
  expect(start.status).toBe(415);
  const cancel = await handle(
    request("/cancel?id=07859af4-4b77-4007-9390-d7017aaabe11", alice, {}, "text/plain")
  );
  expect(cancel.status).toBe(415);
});

test("names the field of an invalid body", async () => {
  const { handle } = await service(neverQuery);
  for (const [body, field] of [
    [{ question: "How many?", mode: "wide" }, "mode"],
    [{ question: "" }, "question"],
    [{ question: "How many?", extra: true }, "extra"],
    [{ question: "How many?", previous: "not-a-uuid" }, "previous"],
  ] as const) {
    const response = await handle(request(`?${selection}`, alice, body));
    expect(response.status).toBe(400);
    expect(await response.json()).toMatchObject({ error: { code: "invalid_question", field } });
  }
});

test("acknowledges a negated widening at once and cancel kills only the owner's job process", async () => {
  const entered = Promise.withResolvers<{ scope: unknown; focus: string[] }>();
  const { handle, children } = await service(async (run) => {
    run.onReading();
    entered.resolve({ scope: run.selection.scope, focus: run.focus });
    return Promise.withResolvers<never>().promise;
  });
  const started = await handle(
    request(`?${selection}`, alice, {
      question: "How many issues are in scope, not across all projects?",
    })
  );
  expect(started.status).toBe(200);
  const job = askJobSchema.parse(await started.json());
  expect(job.status).toBe("planning");
  expect(await entered.promise).toEqual({
    scope: { kind: "roots", roots: ["DEMO-1", "NEXT-2"] },
    focus: [],
  });
  expect((await handle(request(`/status?id=${job.id}`, bob))).status).toBe(404);
  expect((await handle(request(`/cancel?id=${job.id}`, bob, {}))).status).toBe(404);
  expect(children[0]?.killed).toBe(false);
  expect((await settle(handle, job.id)).status).toBe("reading");
  const stopped = await handle(request(`/cancel?id=${job.id}`, alice, {}));
  expect(askJobSchema.parse(await stopped.json()).status).toBe("cancelled");
  expect(children[0]?.killed).toBe(true);
});

// Fails if an answer that the question's process sends after a cancel (its read finished before
// the kill took effect) replaces the cancelled state, so a person would see an answer they stopped.
test("a cancelled question discards an answer that arrives after the cancel", async () => {
  const model = await readModel();
  const store: StoreReader = async function* () {};
  const childDeps: SurfaceDependencies = { model, sources: createSources({}, store), store };
  const reading = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const answered = Promise.withResolvers<void>();
  const spawnSurface: MainRouteDependencies["spawnSurface"] = (_name, receive) => {
    let handler: (message: unknown) => void = () => undefined;
    // Unlike a killed process, this one still delivers what it sends after the kill.
    void runJob(
      childDeps,
      {
        send: (message) => {
          queueMicrotask(() => receive(message));
          if ((message as { type: string }).type === "complete") answered.resolve();
        },
        receive: (next) => {
          handler = next;
        },
      },
      async (run) => {
        run.onReading();
        reading.resolve();
        await release.promise;
        return runQuery(run);
      }
    );
    return {
      pid: 1,
      exited: Promise.withResolvers<number>().promise,
      residentBytes: () => 100_000_000,
      send: (message) => queueMicrotask(() => handler(message)),
      kill: () => undefined,
    };
  };
  const handle = createHandler(
    mainRoutes({
      spawnSurface,
      issueTimelineVisibility: (projects, saved) =>
        issueTimelineReplayVisibility(model.db, projects, saved),
    })
  );
  const job = askJobSchema.parse(
    await (
      await handle(request(`?${selection}`, alice, { question: "How many issues are in scope?" }))
    ).json()
  );
  await reading.promise;
  await handle(request(`/cancel?id=${job.id}`, alice, {}));
  release.resolve();
  // The main process received the late answer before this continuation runs.
  await answered.promise;
  const view = await status(handle, job.id);
  expect(view.status).toBe("cancelled");
  expect(view).not.toHaveProperty("answer");
});

// Fails if nothing stops a question whose process grows without bound, for example model SQL that
// builds a huge string or sort; SQLite's own heap limit is not enforced in this build.
test("a question process over its memory limit is killed and the question fails", async () => {
  const { handle, children } = await service(() => Promise.withResolvers<never>().promise);
  const started = askJobSchema.parse(
    await (await handle(request(`?${selection}`, alice, { question: "What happened?" }))).json()
  );
  const child = children[0];
  if (!child) throw new Error("No Ask process started.");
  child.rss = 3 * 1024 ** 3;
  await child.exited;
  const job = await status(handle, started.id);
  expect(job).toMatchObject({ status: "failed", error: { code: "memory_limit" } });
  expect(child.killed).toBe(true);
});

test("a job process that stops before it answers gives an unknown result, not a hang", async () => {
  const { handle, children } = await service(() => Promise.withResolvers<never>().promise);
  const started = askJobSchema.parse(
    await (await handle(request(`?${selection}`, alice, { question: "What happened?" }))).json()
  );
  children[0]?.kill();
  expect(await settle(handle, started.id)).toMatchObject({
    status: "failed",
    error: { code: "answer_unavailable" },
  });
});

test("gives each store read of a question a query ID and a limit inside the question's deadline", async () => {
  const model = await readModel();
  const limits: (number | undefined)[] = [];
  const ids: (string | undefined)[] = [];
  const store: StoreReader = async function* (_sql, _params, decode, _signal, limit, id) {
    limits.push(limit);
    ids.push(id);
    if (ids.length === 2)
      yield decode({ id: "entry", at: time - 1, kind: "assistant", text: "Fixture" });
  };
  const id = "07859af4-4b77-4007-9390-d7017aaabe11";
  await expect(
    answer(
      { model, store, sources: createSources({}, store) },
      {
        type: "run",
        id,
        input: { question: "Read the evidence." },
        selection: { scope: { kind: "roots", roots: ["DEMO-1"] }, window },
        deadline: Date.now() + 60_000,
      },
      () => undefined,
      async (run) => {
        for await (const _ of run.store("SELECT 1", {}, (row) => row, run.signal, 5)) {
        }
        await run.sources.transcript("host", "session", time - 10, time, null, 1, run.signal, time);
        throw new Error("Fixture stop");
      }
    )
  ).rejects.toThrow("Fixture stop");
  expect(ids).toEqual([`activity-ask-${id}-1`, `activity-ask-${id}-2`]);
  expect(limits).toEqual([5, 3]);
});

test("a follow-up keeps the previous question's issue and refuses a changed selection", async () => {
  const seen: string[][] = [];
  const { handle, children } = await service(async (run) => {
    seen.push(run.focus);
    return {
      kind: "verified",
      text: "Fixture",
      receipt: {
        scope: run.selection.scope,
        window,
        label: "Fixture",
        generation: "fixture",
        publishedAt: new Date(time).toISOString(),
        coverage: [
          { source: "read model", host: null, through: null, state: "unknown", detail: null },
        ],
        refreshError: null,
      },
      focus: run.focus.length ? { named: run.focus, issues: run.focus.length } : null,
      queries: [],
      links: [],
    };
  });
  const first = askJobSchema.parse(
    await (
      await handle(request(`?${selection}`, alice, { question: "Investigate NEXT-3." }))
    ).json()
  );
  expect((await settle(handle, first.id)).status).toBe("complete");
  const moved = await handle(
    request("?root=DEMO-1&from=2025-02-13T00:00:00Z&to=2025-02-14T00:00:00Z", alice, {
      question: "Show the evidence.",
      previous: first.id,
    })
  );
  expect(moved.status).toBe(409);
  const follow = askJobSchema.parse(
    await (
      await handle(
        request(`?${selection}`, alice, { question: "Show the evidence.", previous: first.id })
      )
    ).json()
  );
  expect((await settle(handle, follow.id)).status).toBe("complete");
  expect(seen).toEqual([["NEXT-3"], ["NEXT-3"]]);
  expect(children[1]?.message?.prior).toEqual({
    question: "Investigate NEXT-3.",
    focus: ["NEXT-3"],
    sessions: [],
    sessionHost: null,
    followable: true,
  });
});

// Fails if "Show the transcript." after a scoped count carries the count's issue into a verified
// follow-up: the count read no session, so only an investigation or a named-session answer may be
// followed (acceptance hold at e68fd737, item 1).
test("a follow-up after a count does not carry the count's issue", async () => {
  const seen: string[][] = [];
  const { handle, children } = await service(async (run) => {
    seen.push(run.focus);
    return {
      kind: "verified",
      text: "Fixture",
      receipt: {
        scope: run.selection.scope,
        window,
        label: "Fixture",
        generation: "fixture",
        publishedAt: new Date(time).toISOString(),
        coverage: [
          { source: "read model", host: null, through: null, state: "unknown", detail: null },
        ],
        refreshError: null,
      },
      focus: run.focus.length ? { named: run.focus, issues: run.focus.length } : null,
      queries: [],
      links: [],
    };
  });
  const ask = async (question: string, previous?: string) => {
    const started = askJobSchema.parse(
      await (await handle(request(`?${selection}`, alice, { question, previous }))).json()
    );
    expect((await settle(handle, started.id)).status).toBe("complete");
    return started.id;
  };
  const count = await ask("How many issues are under NEXT-3?");
  await ask("Show the transcript.", count);
  expect(children[1]?.message?.prior).toMatchObject({ focus: ["NEXT-3"], followable: false });
  expect(seen).toEqual([["NEXT-3"], []]);
});

// Fails if a follow-up that names no session reads a session other than the one its previous
// question named.
test("a follow-up keeps the session its previous question named", async () => {
  const model = await readModel();
  const session = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  model.db.run(
    "INSERT INTO memberships VALUES ('DEMO-1', 'host-b', ?, 'Named', 'tester', ?, NULL, 'title')",
    [session, time - 3_600_000]
  );
  model.db.run("INSERT INTO session_spans VALUES ('host-b', ?, ?, ?)", [
    session,
    time - 3_600_000,
    time,
  ]);
  const store: StoreReader = async function* () {};
  const seen = Promise.withResolvers<string[]>();
  await answer(
    { model, store, sources: createSources({}, store) },
    {
      type: "run",
      id: "07859af4-4b77-4007-9390-d7017aaabe11",
      input: { question: "Show the evidence." },
      selection: { scope: { kind: "roots", roots: ["DEMO-1"] }, window },
      prior: {
        question: `What did session ${session} do?`,
        focus: [],
        sessions: [session],
        sessionHost: null,
        followable: true,
      },
      deadline: Date.now() + 60_000,
    },
    () => undefined,
    async (run) => {
      seen.resolve(run.parsed.sessions);
      throw new Error("Fixture stop");
    }
  ).catch(() => undefined);
  expect(await seen.promise).toEqual([session]);
});

// Fails if the session that the first question named is lost after a follow-up that named none.
test("a second follow-up still reads the session the first question named", async () => {
  const session = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  const seen: string[][] = [];
  const { handle, model } = await service(async (run) => {
    seen.push(run.parsed.sessions);
    return {
      kind: "verified",
      text: "Fixture",
      receipt: {
        scope: run.selection.scope,
        window,
        label: "Fixture",
        generation: "fixture",
        publishedAt: new Date(time).toISOString(),
        coverage: [
          { source: "read model", host: null, through: null, state: "unknown", detail: null },
        ],
        refreshError: null,
      },
      focus: null,
      queries: [],
      links: [],
    };
  });
  model.db.run(
    "INSERT INTO memberships VALUES ('DEMO-1', 'host-b', ?, 'Named', 'tester', ?, NULL, 'title')",
    [session, time - 3_600_000]
  );
  model.db.run("INSERT INTO session_spans VALUES ('host-b', ?, ?, ?)", [
    session,
    time - 3_600_000,
    time,
  ]);
  let previous: string | undefined;
  for (const question of [
    `What did session ${session} do?`,
    "Show the evidence links.",
    "Show me the transcript.",
  ]) {
    const job = askJobSchema.parse(
      await (await handle(request(`?${selection}`, alice, { question, previous }))).json()
    );
    expect((await settle(handle, job.id)).status).toBe("complete");
    previous = job.id;
  }
  expect(seen).toEqual([[session], [session], [session]]);
});

// Fails if the job keeps the previous question's issue for a question that is not a bare evidence
// or transcript follow-up of a verified answer (review-final B6).
test("only a verified evidence follow-up inherits the previous question's issue", async () => {
  const model = await readModel();
  const store: StoreReader = async function* () {};
  const focusOf = async (question: string, followable: boolean) => {
    const seen = Promise.withResolvers<string[]>();
    await answer(
      { model, store, sources: createSources({}, store) },
      {
        type: "run",
        id: "07859af4-4b77-4007-9390-d7017aaabe11",
        input: { question },
        selection: { scope: { kind: "roots", roots: ["DEMO-1", "NEXT-2"] }, window },
        prior: {
          question: "Investigate NEXT-3.",
          focus: ["NEXT-3"],
          sessions: [],
          sessionHost: null,
          followable,
        },
        deadline: Date.now() + 60_000,
      },
      () => undefined,
      async (run) => {
        seen.resolve(run.focus);
        throw new Error("Fixture stop");
      }
    ).catch(() => undefined);
    return seen.promise;
  };
  expect(await focusOf("How many issues are in scope?", true)).toEqual([]);
  expect(await focusOf("Show the evidence.", false)).toEqual([]);
  expect(await focusOf("Show the evidence.", true)).toEqual(["NEXT-3"]);
});

// Fails if a follow-up reads a carried issue that is no longer in the selection (the issue tree
// changed between the two questions) instead of refusing it like a named one.
test("a follow-up checks its carried issue against the selection", async () => {
  const model = await readModel();
  const store: StoreReader = async function* () {};
  const follow = (question: string, focus: string[]) =>
    answer(
      { model, store, sources: createSources({}, store) },
      {
        type: "run",
        id: "07859af4-4b77-4007-9390-d7017aaabe11",
        input: { question },
        selection: { scope: { kind: "roots", roots: ["DEMO-1", "NEXT-2"] }, window },
        prior: { question: "Earlier.", focus, sessions: [], sessionHost: null, followable: true },
        deadline: Date.now() + 60_000,
      },
      () => undefined,
      async (run) => {
        throw new Error(`Fixture stop: ${run.focus.join(",")}`);
      }
    );
  await expect(follow("Show the transcript.", ["OTHER-4"])).rejects.toMatchObject({
    code: "scope_conflict",
    message: expect.stringContaining("OTHER-4 is not in the selected scope"),
  });
  await expect(follow("Show the evidence.", ["NEXT-3"])).rejects.toThrow("Fixture stop: NEXT-3");
});

// Fails if a named-session question over stale session spans answers "not linked", a fact Ask
// does not know, instead of failing as unknown (review-final B7).
test("a named session over stale session spans fails as unknown", async () => {
  const model = await readModel();
  model.db.run("UPDATE generation SET session_spans_generation_id = 'older-generation'");
  const store: StoreReader = async function* () {};
  await expect(
    answer(
      { model, store, sources: createSources({}, store) },
      {
        type: "run",
        id: "07859af4-4b77-4007-9390-d7017aaabe11",
        input: { question: "What did session 1b4e28ba-2fa1-11d2-883f-0016d3cca427 do?" },
        selection: { scope: { kind: "roots", roots: ["DEMO-1"] }, window },
        deadline: Date.now() + 60_000,
      },
      () => undefined,
      async () => {
        throw new Error("generation must not run");
      }
    )
  ).rejects.toMatchObject({
    status: 503,
    code: "source_unavailable",
    message: "Session links need the next refresh before Ask can read them. The result is unknown.",
  });
});

// Fails if a question whose process cannot start stays counted as active until the deadline.
test("a question whose process cannot start fails at once and frees its place", async () => {
  const handle = createHandler(
    mainRoutes({
      issueTimelineVisibility: () => ({
        held: false,
        revision: "unused",
        witnesses: null,
        generation: null,
        needsRevalidation: false,
        possibleOriginHold: false,
        witnessesMatch: false,
      }),
      spawnSurface: () => {
        throw new Error("spawn failed");
      },
    })
  );
  for (let round = 0; round < 3; round++) {
    const response = await handle(request(`?${selection}`, alice, { question: "What happened?" }));
    expect(response.status).toBe(200);
    const job = askJobSchema.parse(await response.json());
    expect(job).toMatchObject({ status: "failed", error: { code: "answer_unavailable" } });
  }
});

// Fails if callers together can start more question processes than the service allows.
test("the service runs at most eight question processes across all callers", async () => {
  const { handle, children } = await service(() => Promise.withResolvers<never>().promise);
  const statuses: number[] = [];
  for (let caller = 0; caller < 5; caller++)
    for (let question = 0; question < 2; question++)
      statuses.push(
        (
          await handle(
            request(`?${selection}`, `caller-${caller}@example.com`, { question: "What happened?" })
          )
        ).status
      );
  expect(statuses).toEqual([200, 200, 200, 200, 200, 200, 200, 200, 429, 429]);
  expect(children).toHaveLength(8);
});

test("a bad pull request number keeps its own failure code", () => {
  expect(failureCode("invalid_pull_number")).toBe("invalid_pull_number");
});
