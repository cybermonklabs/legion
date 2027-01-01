import { afterEach, expect, test } from "bun:test";
import { copyFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type AskInput, type AskJob, askJobSchema } from "../../../shared/ask";
import { accessMessage, accessUnverified, errorSchema } from "../../../shared/contract";
import type { CurrentGrant } from "../../access";
import { callerHeader, createHandler } from "../../http";
import { openModel } from "../../model";
import {
  holdIssueTimelineVisibility,
  issueTimelineReplayVisibility,
} from "../../model/issue-timeline";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import type {
  MainRouteDependencies,
  SurfaceChild,
  SurfaceDependencies,
} from "../../surface-modules";
import { mainRoutes } from "./index";
import { answer, failureCode, type RunMessage, runJob, shownCollector } from "./job";
import { createQuery, runQuery } from "./query";
import { type ReadRequest, readModel as readAskModel } from "./read";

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

// Every row starts from the same refreshed read model, so the file refreshes it once and each row
// opens a copy of its database file.
const models = temporaryDirectory("activity-ask-routes", {
  root: memoryRoot({ need: 64 * 1024 * 1024 }),
});
let template: Promise<string> | undefined;
let copies = 0;
const rowCopies: string[] = [];
afterEach(() => {
  for (const path of rowCopies.splice(0))
    for (const suffix of ["", "-wal", "-shm"]) rmSync(`${path}${suffix}`, { force: true });
});

async function readModel() {
  template ??= refreshedModel();
  const path = join(models, `row-${++copies}.sqlite`);
  copyFileSync(await template, path);
  rowCopies.push(path);
  return openModel(path);
}

async function refreshedModel() {
  const path = join(models, "template.sqlite");
  const model = openModel(path);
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
  try {
    await model.refresh(
      sources,
      { from: time - 86_400_000, to: time },
      new AbortController().signal
    );
  } finally {
    model.close();
  }
  return path;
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
  beforeReplay?: () => Promise<void>,
  currentGrant?: CurrentGrant
) {
  const model = await readModel();
  const childDeps: SurfaceDependencies = { model, sources: createSources({}, store), store };
  const children: Child[] = [];
  const spawnSurface: MainRouteDependencies["spawnSurface"] = (name, receive) => {
    expect(name).toBe("ask");
    const exited = Promise.withResolvers<number>();
    let handler: (message: unknown) => void = () => undefined;
    const child: Child = {
      started: Promise.resolve(children.length + 1),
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
  let visibilityFails = false;
  let held: boolean | "unreadable" = false;
  let withholds = false;
  const handle = createHandler(
    mainRoutes({
      spawnSurface,
      currentGrant,
      issueTimelineVisibility: (projects, saved) => {
        if (visibilityFails) throw new Error("Planted visibility read failure.");
        return issueTimelineReplayVisibility(model.db, projects, saved);
      },
      scopeHeld: () => {
        if (held === "unreadable") throw new Error("Planted hold read failure.");
        return held;
      },
      answerWithholds: () => withholds,
    })
  );
  return {
    handle,
    children,
    model,
    failVisibilityRead(fails: boolean) {
      visibilityFails = fails;
    },
    /** Sets what a hold check of the question's scope answers. */
    holdScope(next: boolean | "unreadable") {
      held = next;
    },
    /** Sets what a check of a saved answer's shown sessions answers: true when a hold withholds one. */
    withholdShown(next: boolean) {
      withholds = next;
    },
  };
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
const demoEventCountQuestion = "How many issue events were recorded for DEMO-1?";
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
type EventsProject = "DEMO" | "FORMER" | "OPEN" | "EMPTY";

async function issueEventsService({
  withdrawProject = "DEMO",
  recordInitialWitness = true,
  missingWitnesses = [],
  demoLabel = demoEvent.label,
  includeFormerProject = withdrawProject === "FORMER",
  includeFormerPull = true,
  selectionQuery,
  includeDispatch = false,
  onRows,
  beforeReplay,
  currentGrant,
  beforeRead,
}: {
  withdrawProject?: EventsProject;
  recordInitialWitness?: boolean;
  missingWitnesses?: EventsProject[];
  demoLabel?: string;
  includeFormerProject?: boolean;
  includeFormerPull?: boolean;
  selectionQuery?: string;
  includeDispatch?: boolean;
  onRows?: (rows: EventEvidence[]) => Promise<void>;
  beforeReplay?: () => Promise<void>;
  currentGrant?: CurrentGrant;
  /** Runs in the question's process just before each read of the snapshot. */
  beforeRead?: (model: SurfaceDependencies["model"], read: ReadRequest) => void;
} = {}) {
  const query = createQuery({
    reader: (model, read) => {
      beforeRead?.(model, read);
      return readAskModel(model, read);
    },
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
          question === mixedEventCountQuestion || question === demoEventCountQuestion
            ? "SELECT count(*) AS n FROM issue_events"
            : "SELECT id, label, href FROM issue_events ORDER BY id",
      };
    },
  });
  const { handle, children, model, failVisibilityRead, withholdShown } = await service(
    query,
    undefined,
    beforeReplay,
    currentGrant
  );
  const observedAt = model.current()?.observedAt ?? time;
  const cut = { from: time - 86_400_000, to: time, observedAt, previous: null };
  const nextCut = { ...cut, observedAt: observedAt + 1 };
  const signal = new AbortController().signal;
  const moved = includeFormerProject;
  const witnesses = [
    { project: "DEMO", issueKey: "DEMO-2" },
    { project: "OPEN", issueKey: "OPEN-1" },
    ...(moved ? [{ project: "FORMER", issueKey: "FORMER-1" }] : []),
  ];
  const withdrawn = new Set<string>();
  const unwitnessed = new Set<string>(missingWitnesses);
  if (!recordInitialWitness) unwitnessed.add(withdrawProject);
  let formerPullVisible = includeFormerPull;
  let formerCopyLabel: string | undefined;
  let demoMarkLabel = demoLabel;
  let demoProject = "DEMO";
  let demoOrigin: string | undefined;
  let demoEventVisible = true;
  let demoIssueVisible = true;
  let openOrigin: EventsProject = "OPEN";
  let openEventVisible = true;
  let openRelatedProject: EventsProject | null = null;
  let pauseIssues: (() => Promise<void>) | undefined;
  const data = {
    async *issues() {
      await pauseIssues?.();
      for (const { project, issueKey } of [
        ...(demoIssueVisible ? [{ project: demoProject, issueKey: "DEMO-1" }] : []),
        ...(openRelatedProject === null
          ? []
          : [{ project: openRelatedProject, issueKey: "OPEN-2" }]),
        ...witnesses,
      ])
        yield { key: issueKey, project, title: issueKey, status: null, ancestors: [] };
    },
    async visibleProjects() {
      return witnesses.filter(
        ({ project }) => !withdrawn.has(project) && !unwitnessed.has(project)
      );
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {
      if (includeDispatch)
        yield {
          issueKey: "DEMO-1",
          id: "dispatch-note",
          at: time - 500,
          kind: "comment",
          label: "Dispatch fixture",
          href: null,
        };
    },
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
              ? [{ ...demoEvent, label: demoMarkLabel, at: time - 1000, kind: "stage.review" }]
              : [],
          },
          {
            project: openOrigin,
            issueKey: "OPEN-1",
            version: "open",
            marks: openEventVisible
              ? [{ ...openEvent, at: time - 1000, kind: "stage.review" }]
              : [],
          },
          ...(moved && (formerPullVisible || formerCopyLabel !== undefined)
            ? [
                {
                  project: "FORMER",
                  issueKey: "DEMO-1",
                  version: "former",
                  marks: [
                    ...(formerPullVisible
                      ? [{ ...formerEvent, at: time - 2000, kind: "pull.opened" }]
                      : []),
                    ...(formerCopyLabel === undefined
                      ? []
                      : [
                          {
                            ...demoEvent,
                            label: formerCopyLabel,
                            at: time - 1000,
                            kind: "stage.review",
                          },
                        ]),
                  ],
                },
              ]
            : []),
        ],
      };
    },
  } satisfies Sources;
  await model.refresh(data, cut, signal);

  const jobSelections = new Map<string, string>();
  const selectionFor = (question: string) =>
    selectionQuery ??
    (question === openEventsQuestion
      ? issueEventsSelection.replace("root=DEMO-1&related=", "root=")
      : question === demoEventsQuestion || question === demoEventCountQuestion
        ? issueEventsSelection.replace("&related=OPEN-1", "")
        : issueEventsSelection);

  function replay(
    id: string,
    route: AnswerRoute = "status",
    question = demoEventsQuestion,
    caller = alice
  ) {
    if (route === "status") return handle(request(`/status?id=${id}`, caller));
    if (route === "cancel") return handle(request(`/cancel?id=${id}`, caller, {}));
    return handle(
      request(`?${jobSelections.get(id) ?? selectionFor(question)}`, caller, {
        question,
        mode: "exploratory",
        previous: id,
      })
    );
  }

  type StartOptions = Pick<AskInput, "mode" | "previous"> & { caller?: string; query?: string };

  async function start(question: string, { caller = alice, query, ...options }: StartOptions = {}) {
    const previousChild = children.at(-1);
    const url =
      (options.previous && jobSelections.get(options.previous)) || query || selectionFor(question);
    const response = await handle(
      request(`?${url}`, caller, { question, mode: "exploratory", ...options })
    );
    expect(response.status).toBe(200);
    const { id } = askJobSchema.parse(await response.json());
    jobSelections.set(id, url);
    const child = children.at(-1);
    if (!child || child === previousChild) throw new Error("Ask did not start a child.");
    return { id, exited: child.exited };
  }

  async function completed(question: string, options?: StartOptions) {
    const { id, exited } = await start(question, options);
    await exited;
    return readAskJob(await replay(id, "status", question, options?.caller));
  }

  async function withdraw(check?: () => Promise<void>, project = withdrawProject) {
    const before = model.current()?.id;
    const reading = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    withdrawn.add(project);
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

  async function refuseReceipt(kind: "missing" | "stale" | "partial") {
    const before = model.current()?.id;
    await expect(
      model.refresh(
        {
          ...data,
          async issueTimeline(requestedCut) {
            if (kind === "missing") return null;
            if (kind === "partial")
              return { ...(await data.issueTimeline(requestedCut)), base: "uncertified" };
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
    failVisibilityRead,
    handle,
    completed,
    model,
    replay,
    start,
    withholdShown,
    withdraw,
    refuseReceipt,
    setOpenRelatedProject(project: EventsProject | null) {
      openRelatedProject = project;
    },
    omitDemoIssue() {
      demoIssueVisible = false;
    },
    moveDemoToOpen(keepOrigin = false) {
      if (keepOrigin) demoOrigin ??= demoProject;
      demoProject = "OPEN";
    },
    publishDemoFromFormer() {
      demoOrigin = "FORMER";
    },
    publishDemoFromOriginal() {
      demoOrigin = undefined;
    },
    setOpenOrigin(project: EventsProject) {
      openOrigin = project;
    },
    omitOpenEvent() {
      openEventVisible = false;
    },
    changeDemoLabel(label: string) {
      demoMarkLabel = label;
    },
    restoreDemo() {
      demoIssueVisible = true;
      demoEventVisible = true;
    },
    includeFormerPull() {
      formerPullVisible = true;
    },
    includeFormerCopy(label: string) {
      formerCopyLabel = label;
    },
    omitDemoEvent() {
      demoEventVisible = false;
    },
    omitFormerPull() {
      formerPullVisible = false;
    },
    returnWitness(issueKey?: string, project = withdrawProject) {
      withdrawn.delete(project);
      unwitnessed.delete(project);
      if (issueKey) {
        const witness = witnesses.find((witness) => witness.project === project);
        if (!witness) throw new Error("The fixture needs a project witness to replace.");
        witness.issueKey = issueKey;
      }
    },
    publish(keepWitnesses = true, withdrawnProjects?: readonly EventsProject[]) {
      const { visibleProjects: _visibleProjects, ...withoutWitnesses } = data;
      return model.refresh(
        {
          ...(keepWitnesses ? data : withoutWitnesses),
          async issueTimeline(requestedCut) {
            return { ...(await data.issueTimeline(requestedCut)), withdrawnProjects };
          },
        },
        nextCut,
        signal
      );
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

async function expectUnknownEvents(response: Response, code = "access_denied") {
  expect(response.status).toBe(code === "access_denied" ? 403 : 409);
  const body = await response.text();
  const { error } = errorSchema.parse(JSON.parse(body));
  expect(error.code).toBe(code);
  if (code === "answer_visibility_unverified") {
    expect(error.message).toMatch(/visibility.*unknown/i);
    expect(error.message).toMatch(/ask again/i);
  }
  for (const event of [demoEvent, formerEvent]) {
    expect(body).not.toContain(event.id);
    expect(body).not.toContain(event.label);
    expect(body).not.toContain(event.href);
  }
  expect(body).not.toContain("Recorded events:");
}

async function expectGrantRefusal(response: Response, status: number, code: string) {
  const body = await response.text();
  expect(response.status).toBe(status);
  const payload = JSON.parse(body);
  const { error } = errorSchema.parse(payload);
  expect(error.code).toBe(code);
  if (status === 403 || status === 503) expect(error.message).toBe(accessMessage);
  expect(payload).not.toHaveProperty("answer");
  expect(body).not.toContain("Dispatch fixture");
  expect(body).not.toContain("dispatch-note");
  expect(body).not.toContain(demoEvent.label);
}

test("saved Ask grant refuses revoked, reissued and persisted withdrawals within scope", async () => {
  let grant: string | null = "demo-first";
  let unavailable = false;
  const fixture = await issueEventsService({
    includeDispatch: true,
    async currentGrant({ caller, scope }) {
      if (caller !== alice || scope.kind !== "roots" || !scope.roots.includes("DEMO-1"))
        return "unrelated";
      if (unavailable) throw new Error("Planted grant verifier outage.");
      return grant;
    },
  });
  const question = "Investigate DEMO-1.";
  const options = { mode: "scoped" } as const;
  try {
    const saved = await fixture.completed(question, options);
    if (saved.status !== "complete") throw new Error("The fixture needs a scoped answer.");
    expect(saved.answer.queries).toContainEqual(
      expect.objectContaining({
        source: "Activity snapshot: Dispatch events",
        rows: [expect.objectContaining({ id: "dispatch-note", label: "Dispatch fixture" })],
      })
    );
    const otherCaller = await fixture.completed(question, { ...options, caller: bob });
    const otherScope = await fixture.completed(openEventsQuestion);
    expect(otherCaller.status).toBe("complete");
    expectEventAnswer(otherScope, [openEvent], "OPEN review");

    grant = null;
    const processes = fixture.children.length;
    for (const route of answerRoutes)
      await expectGrantRefusal(await fixture.replay(saved.id, route), 403, "access_denied");
    await expectGrantRefusal(
      await fixture.handle(request(`?${issueEventsSelection}`, alice, { question, ...options })),
      403,
      "access_denied"
    );
    await expectGrantRefusal(
      await fixture.replay(saved.id, "status", question, bob),
      404,
      "ask_not_found"
    );
    expect(await readAskJob(await fixture.replay(otherScope.id))).toEqual(otherScope);
    expect(await readAskJob(await fixture.replay(otherCaller.id, "status", question, bob))).toEqual(
      otherCaller
    );
    expect(fixture.children).toHaveLength(processes);

    unavailable = true;
    await expectGrantRefusal(await fixture.replay(saved.id), 503, accessUnverified);
    unavailable = false;
    grant = "demo-reissued";
    await expectGrantRefusal(await fixture.replay(saved.id), 409, "stale_generation");

    const reissued = await fixture.completed(question, options);
    expect(reissued.status).toBe("complete");
    await fixture.withdraw();
    await expectGrantRefusal(await fixture.replay(reissued.id), 403, "access_denied");
    fixture.returnWitness();
    await fixture.publish();
    await expectGrantRefusal(await fixture.replay(reissued.id), 409, "stale_generation");
    expect(await readAskJob(await fixture.replay(otherScope.id))).toEqual(otherScope);
  } finally {
    fixture.model.close();
  }
});

test("saved Ask grant is checked again after asynchronous issue replay verification", async () => {
  let grant: string | null = "demo-first";
  const checked = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const fixture = await issueEventsService({
    async currentGrant() {
      return grant;
    },
    async beforeReplay() {
      checked.resolve();
      await release.promise;
    },
  });
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    expectEventAnswer(saved, [demoEvent], "DEMO review");
    fixture.moveDemoToOpen();
    await fixture.publish();
    const replay = fixture.replay(saved.id);
    expect(
      await Promise.race([checked.promise.then(() => "checked"), replay.then(() => "sent")])
    ).toBe("checked");
    grant = null;
    release.resolve();
    await expectGrantRefusal(await replay, 403, "access_denied");
  } finally {
    release.resolve();
    fixture.model.close();
  }
});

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

const stockCounts = [
  ["selected root", "root=DEMO-1", "How many issues are in scope?", 1],
  ["named issue", "scope=all", "How many issues are under DEMO-1?", 1],
  ["whole project", "project=DEMO", "How many issues are in scope?", 2],
  ["all projects", "scope=all", "How many issues are in scope?", 3],
] as const;

test.each(
  answerRoutes.flatMap((route) =>
    stockCounts.map(
      ([kind, scope, question, count]) => [kind, route, scope, question, count] as const
    )
  )
)(
  "saved stock Ask count rechecks withdrawal for %s via %s",
  async (_, route, scope, question, count) => {
    const fixture = await issueEventsService();
    const bounds = "&from=2025-02-13T00:00:00Z&to=2025-02-14T00:00:00Z";
    try {
      const saved = await fixture.completed(question, { mode: "scoped", query: scope + bounds });
      const open = await fixture.completed("How many issues are in scope?", {
        mode: "scoped",
        query: `root=OPEN-1${bounds}`,
      });
      if (saved.status !== "complete" || open.status !== "complete")
        throw new Error("The fixture needs completed scoped counts.");
      expect(saved.answer.queries.map(({ rows }) => rows)).toEqual([[{ count }]]);
      expect(open.answer.queries.map(({ rows }) => rows)).toEqual([[{ count: 1 }]]);
      const children = fixture.children.length;

      await fixture.withdraw();
      await expectGrantRefusal(await fixture.replay(saved.id, route), 403, "access_denied");
      expect(await readAskJob(await fixture.replay(open.id))).toEqual(open);

      fixture.returnWitness();
      await fixture.publish();
      await expectGrantRefusal(await fixture.replay(saved.id, route), 409, "stale_generation");
      expect(await readAskJob(await fixture.replay(open.id))).toEqual(open);
      expect(fixture.children).toHaveLength(children);
    } finally {
      fixture.model.close();
    }
  }
);

test("a saved stock Ask count rechecks a withdrawal recorded during grant verification", async () => {
  const checking = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  let pause = false;
  const fixture = await issueEventsService({
    async currentGrant() {
      if (pause) {
        checking.resolve();
        await release.promise;
      }
      return "current";
    },
  });
  try {
    const saved = await fixture.completed("How many issues are in scope?", {
      mode: "scoped",
      query: issueEventsSelection.replace("&related=OPEN-1", ""),
    });
    expect(saved.status).toBe("complete");
    pause = true;
    const replay = fixture.replay(saved.id);
    expect(
      await Promise.race([checking.promise.then(() => "checking"), replay.then(() => "sent")])
    ).toBe("checking");
    await fixture.withdraw();
    release.resolve();
    await expectGrantRefusal(await replay, 403, "access_denied");
  } finally {
    release.resolve();
    fixture.model.close();
  }
});

test("issue events refuse a fresh DEMO read while an unrelated issue count stays complete", async () => {
  const fixture = await issueEventsService();
  try {
    const count = await fixture.completed("How many issues are in scope?", {
      mode: "scoped",
      query: issueEventsSelection.replace("root=DEMO-1&related=", "root="),
    });
    expect(count.status).toBe("complete");
    await fixture.withdraw();
    expect(await readAskJob(await fixture.replay(count.id))).toEqual(count);
    const fresh = await fixture.completed(demoEventsQuestion);
    expect(fresh).toMatchObject({ status: "failed", error: { code: "access_denied" } });
    expect(fresh).not.toHaveProperty("answer");
  } finally {
    fixture.model.close();
  }
});

// Fails if a saved answer whose visibility read fails is answered, or refused without the code
// that clients use for an access check that could not run.
test("a saved Ask answer whose visibility read fails returns 503 access_unverified", async () => {
  const fixture = await issueEventsService();
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    expectEventAnswer(saved, [demoEvent], "DEMO review");
    fixture.failVisibilityRead(true);
    for (const route of answerRoutes)
      await expectGrantRefusal(await fixture.replay(saved.id, route), 503, accessUnverified);
    fixture.failVisibilityRead(false);
    expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
  } finally {
    fixture.model.close();
  }
});

// Fails if a hold recorded after a question started lets its read answer, or ends it with a code
// other than the access_denied of a saved answer under the same hold.
test.each([
  ["issue count", "How many issues are in scope?", "scoped", false],
  ["issue events", demoEventsQuestion, "exploratory", true],
] as const)(
  "a hold recorded while a fresh %s question runs ends it with access_denied",
  async (_, question, mode, events) => {
    let plantHold = false;
    const fixture = await issueEventsService({
      beforeRead(model, read) {
        const readsEvents =
          read.explore?.tables.some(({ name }) => name === "issue_events") ||
          read.statements.some(({ issueEvents }) => issueEvents);
        if (!plantHold || (events && !readsEvents)) return;
        plantHold = false;
        holdIssueTimelineVisibility(model.db, model.current()?.id ?? "", ["DEMO"]);
      },
    });
    try {
      plantHold = true;
      const fresh = await fixture.completed(question, {
        mode,
        query: issueEventsSelection.replace("&related=OPEN-1", ""),
      });
      expect(fresh).toMatchObject({
        status: "failed",
        error: { code: "access_denied", message: accessMessage },
      });
      expect(fresh).not.toHaveProperty("answer");
      expect(
        fixture.model.db
          .query("SELECT project FROM issue_timeline_project_holds WHERE active = 1")
          .all()
      ).toEqual([{ project: "DEMO" }]);
    } finally {
      fixture.model.close();
    }
  }
);

// Fails if a question whose hold read fails still answers, or ends without the code that clients
// use for an access check that could not run.
test("a fresh question whose hold read fails ends it with access_unverified", async () => {
  let breakHoldRead = false;
  const fixture = await issueEventsService({
    beforeRead(model) {
      if (!breakHoldRead) return;
      breakHoldRead = false;
      model.db.run("ALTER TABLE issue_timeline_withdrawal_scope RENAME TO moved_withdrawal_scope");
    },
  });
  const options = {
    mode: "scoped",
    query: "root=OPEN-1&from=2025-02-13T00:00:00Z&to=2025-02-14T00:00:00Z",
  } as const;
  try {
    breakHoldRead = true;
    const fresh = await fixture.completed("How many issues are in scope?", options);
    expect(fresh).toMatchObject({
      status: "failed",
      error: { code: accessUnverified, message: accessMessage },
    });
    expect(fresh).not.toHaveProperty("answer");
    fixture.model.db.run(
      "ALTER TABLE moved_withdrawal_scope RENAME TO issue_timeline_withdrawal_scope"
    );
    expect(await fixture.completed("How many issues are in scope?", options)).toMatchObject({
      status: "complete",
    });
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
  "issue events refuse a saved Ask answer after %s restoration",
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
        if (restoration !== "refused")
          for (const route of answerRoutes)
            await expectUnknownEvents(
              await fixture.replay(job.id, route, question),
              "stale_generation"
            );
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
    await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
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
    await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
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
  "issue events refuse previously held moved-issue evidence after %s restoration",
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
      await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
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
    await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
  } finally {
    fixture.model.close();
  }
});
test.each([...answerRoutes])(
  "withdrawal scope keeps a dropped origin held via %s",
  async (route) => {
    const fixture = await issueEventsService({
      withdrawProject: "FORMER",
      includeFormerPull: false,
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      expectEventAnswer(saved, [demoEvent], "DEMO review");
      fixture.publishDemoFromFormer();
      await fixture.publish();
      const { db } = fixture.model;
      expect(
        db
          .query("SELECT project FROM issue_timeline_marker_projects WHERE id = ?")
          .all(demoEvent.id)
      ).toEqual([{ project: "FORMER" }]);
      await fixture.withdraw();
      fixture.publishDemoFromOriginal();
      fixture.omitDemoEvent();
      const before = fixture.model.current()?.id;
      expect((await fixture.publish()).id).not.toBe(before);
      expect(
        db.query("SELECT active FROM issue_timeline_project_holds WHERE project = 'FORMER'").get()
      ).toEqual({ active: 1 });
      expect(
        db.query("SELECT project FROM issue_timeline_versions WHERE project = 'FORMER'").all()
      ).toEqual([]);
      expect(db.query("SELECT id FROM markers WHERE id = ?").get(demoEvent.id)).toBeNull();
      expect(db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()).toEqual({
        project: "DEMO",
      });
      expect(
        db.query("SELECT issue_key FROM visible_projects WHERE project = 'DEMO'").get()
      ).toEqual({ issue_key: "DEMO-2" });
      const processes = fixture.children.length;
      await expectUnknownEvents(await fixture.replay(saved.id, route));
      expect(fixture.children).toHaveLength(processes);
    } finally {
      fixture.model.close();
    }
  }
);

test("withdrawal scope keeps an absent moved issue held", async () => {
  const fixture = await issueEventsService({ withdrawProject: "OPEN" });
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    expectEventAnswer(saved, [demoEvent], "DEMO review");
    fixture.moveDemoToOpen();
    await fixture.publish();
    const { db } = fixture.model;
    expect(db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()).toEqual({
      project: "OPEN",
    });
    await fixture.withdraw();
    fixture.omitDemoIssue();
    fixture.omitDemoEvent();
    const before = fixture.model.current()?.id;
    expect((await fixture.publish()).id).not.toBe(before);
    expect(
      db.query("SELECT active FROM issue_timeline_project_holds WHERE project = 'OPEN'").get()
    ).toEqual({ active: 1 });
    expect(db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()).toBeNull();
    const processes = fixture.children.length;
    for (const route of answerRoutes)
      await expectUnknownEvents(await fixture.replay(saved.id, route));
    expect(fixture.children).toHaveLength(processes);
    fixture.returnWitness();
    fixture.restoreDemo();
    await fixture.publish();
    await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
  } finally {
    fixture.model.close();
  }
});

const racingHolds = (["full", "partial", "none"] as const).flatMap((receipt) =>
  (["unchanged", "new", "dropped"] as const).flatMap((origin) => {
    const routes = origin === "new" && receipt === "none" ? answerRoutes : (["status"] as const);
    return routes.map((route) => [receipt, origin, route] as const);
  })
);

test.each([...racingHolds, ["repeat", "new", "status"] as const])(
  "withdrawal scope with %s receipt and %s origin racing %s",
  async (receipt, origin, route) => {
    for (const originalWitness of [true, false]) {
      const project = origin === "unchanged" ? "DEMO" : "FORMER";
      const earlier = receipt === "repeat" || project === "DEMO" ? "FORMER" : "DEMO";
      const checked = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const fixture = await issueEventsService({
        withdrawProject: project,
        includeFormerProject: true,
        includeFormerPull: origin === "unchanged",
        missingWitnesses: originalWitness ? [] : ["DEMO", "OPEN"],
        async beforeReplay() {
          checked.resolve();
          await release.promise;
        },
      });
      try {
        fixture.returnWitness(undefined, "DEMO");
        if (receipt === "repeat") fixture.publishDemoFromFormer();
        await fixture.publish();
        await fixture.withdraw(undefined, earlier);
        fixture.returnWitness(undefined, earlier);
        await fixture.publish();
        const { db } = fixture.model;
        const readHold = () =>
          db
            .query<{ withdrawal: string; active: number }, [EventsProject]>(
              "SELECT withdrawal, active FROM issue_timeline_project_holds WHERE project = ?"
            )
            .get(project);
        const priorHold = readHold();
        if (receipt === "repeat") {
          expect(priorHold).toEqual({ active: 0, withdrawal: expect.any(String) });
          expect(
            db
              .query("SELECT project FROM issue_timeline_marker_projects WHERE id = ?")
              .get(demoEvent.id)
          ).toEqual({ project: "FORMER" });
          fixture.publishDemoFromOriginal();
          await fixture.publish();
        } else {
          expect(priorHold).toBeNull();
        }
        const saved = await fixture.completed(demoEventsQuestion);
        const open = await fixture.completed(openEventsQuestion);
        fixture.moveDemoToOpen(true);
        if (project === "FORMER") fixture.publishDemoFromFormer();
        await fixture.publish();
        const processes = fixture.children.length;
        const pending = fixture.replay(saved.id, route);
        if (originalWitness) {
          await Promise.race([
            checked.promise,
            pending.then(() => {
              throw new Error("Replay did not start verification.");
            }),
          ]);
        } else {
          await expectUnknownEvents(await pending, "answer_visibility_unverified");
        }
        await fixture.withdraw();
        if (origin === "dropped") {
          fixture.publishDemoFromOriginal();
          fixture.omitDemoEvent();
        }
        if (origin === "dropped" || receipt === "full") await fixture.publish();
        if (receipt === "partial") {
          fixture.returnWitness();
          await fixture.refuseReceipt("partial");
        }
        expect(
          fixture.model.db
            .query("SELECT project FROM issue_timeline_project_holds WHERE active = 1")
            .all()
        ).toEqual([{ project }]);
        if (receipt === "repeat") {
          const currentHold = readHold();
          expect(currentHold).toEqual({ active: 1, withdrawal: expect.any(String) });
          expect(currentHold?.withdrawal).not.toBe(priorHold?.withdrawal);
          expect(db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()).toEqual({
            project: "OPEN",
          });
        }
        release.resolve();
        await expectUnknownEvents(
          await (originalWitness ? pending : fixture.replay(saved.id, route))
        );
        expect(await readAskJob(await fixture.replay(open.id))).toEqual(open);
        expect(fixture.children).toHaveLength(processes + Number(originalWitness));
      } finally {
        release.resolve();
        fixture.model.close();
      }
    }
  }
);

test("withdrawal scope leaves an unrelated unwitnessed answer readable", async () => {
  const fixture = await issueEventsService({ missingWitnesses: ["OPEN"] });
  try {
    const open = await fixture.completed(openEventsQuestion);
    expectEventAnswer(open, [openEvent], "OPEN review");
    expect(
      fixture.model.db.query("SELECT 1 FROM visible_projects WHERE project = 'OPEN'").get()
    ).toBeNull();
    await fixture.withdraw();
    expect(await readAskJob(await fixture.replay(open.id))).toEqual(open);
    fixture.returnWitness();
    await fixture.publish();
    expect(
      fixture.model.db
        .query("SELECT active FROM issue_timeline_project_holds WHERE project = 'DEMO'")
        .get()
    ).toEqual({ active: 0 });
    const processes = fixture.children.length;
    for (const route of ["status", "cancel"] as const)
      expect(await readAskJob(await fixture.replay(open.id, route))).toEqual(open);
    expect(fixture.children).toHaveLength(processes);
    expectEventAnswer(
      await fixture.completed(openEventsQuestion, { previous: open.id }),
      [openEvent],
      "OPEN review"
    );
  } finally {
    fixture.model.close();
  }
});

test.each(["witnessed", "unwitnessed"])(
  "withdrawal scope takes priority over replay capacity when the unrelated answer is %s",
  async (openWitness) => {
    const release = Promise.withResolvers<void>();
    let occupy = false;
    const entered = Promise.withResolvers<void>();
    let paused = 0;
    const fixture = await issueEventsService({
      withdrawProject: "FORMER",
      includeFormerPull: false,
      missingWitnesses: openWitness === "unwitnessed" ? ["OPEN"] : [],
      async onRows() {
        if (!occupy) return;
        if (++paused === 8) entered.resolve();
        await release.promise;
      },
    });
    const occupants: Promise<number>[] = [];
    try {
      const held = await fixture.completed(demoEventsQuestion);
      const open = await fixture.completed(openEventsQuestion);
      expect(
        fixture.model.db
          .query("SELECT issue_key FROM visible_projects WHERE project = 'OPEN'")
          .get()
      ).toEqual(openWitness === "unwitnessed" ? null : { issue_key: "OPEN-1" });
      fixture.publishDemoFromFormer();
      await fixture.publish();
      await fixture.withdraw();
      occupy = true;
      for (let index = 0; index < 8; index++) {
        const caller = `occupant-${index}@example.com`;
        const response = await fixture.handle(
          request(`?${issueEventsSelection}`, caller, {
            question: openEventsQuestion,
            mode: "exploratory",
          })
        );
        expect(response.status).toBe(200);
        const child = fixture.children.at(-1);
        if (!child) throw new Error("Expected a running Ask child.");
        occupants.push(child.exited);
      }
      await Promise.race([
        entered.promise,
        ...occupants.map((exited) =>
          exited.then(() => {
            throw new Error("An occupant exited before reaching the capacity check.");
          })
        ),
      ]);
      const processes = fixture.children.length;
      for (const route of ["status", "cancel"] as const) {
        await expectUnknownEvents(await fixture.replay(held.id, route));
        expect(await readAskJob(await fixture.replay(open.id, route))).toEqual(open);
      }
      const followUp = await fixture.replay(open.id, "previous", openEventsQuestion);
      expect(followUp.status).toBe(429);
      expect(errorSchema.parse(await followUp.json()).error.code).toBe("ask_busy");
      expect(fixture.children).toHaveLength(processes);

      fixture.returnWitness();
      await fixture.publish();
      await expectUnknownEvents(await fixture.replay(held.id), "stale_generation");
      for (const route of ["status", "cancel"] as const)
        expect(await readAskJob(await fixture.replay(open.id, route))).toEqual(open);
      expect(fixture.children).toHaveLength(processes);
      release.resolve();
      await Promise.all(occupants);
      occupy = false;
      expectEventAnswer(
        await fixture.completed(openEventsQuestion, { previous: open.id }),
        [openEvent],
        "OPEN review"
      );
    } finally {
      release.resolve();
      await Promise.all(occupants);
      fixture.model.close();
    }
  }
);

test.each([
  ["full", "unchanged"],
  ["full", "new"],
  ["full", "dropped"],
  ["partial", "unchanged"],
  ["partial", "new"],
  ["partial", "dropped"],
  ["none", "unchanged"],
  ["none", "new"],
  ["none", "dropped"],
] as const)("withdrawal scope after %s restoration with %s origin", async (receipt, origin) => {
  for (const originalWitness of [true, false]) {
    const project = origin === "unchanged" ? "DEMO" : "FORMER";
    const fixture = await issueEventsService({
      withdrawProject: project,
      includeFormerPull: false,
      missingWitnesses: originalWitness ? [] : ["DEMO", "OPEN"],
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      const open = await fixture.completed(openEventsQuestion);
      expectEventAnswer(saved, [demoEvent], "DEMO review");
      expectEventAnswer(open, [openEvent], "OPEN review");
      if (project === "FORMER") fixture.publishDemoFromFormer();
      fixture.returnWitness(undefined, "DEMO");
      await fixture.publish();
      expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
      await fixture.withdraw();
      if (origin === "dropped") {
        fixture.publishDemoFromOriginal();
        fixture.omitDemoEvent();
        await fixture.publish();
        expect(
          fixture.model.db
            .query("SELECT 1 FROM issue_timeline_versions WHERE project = 'FORMER'")
            .get()
        ).toBeNull();
        expect(
          fixture.model.db.query("SELECT id FROM markers WHERE id = ?").get(demoEvent.id)
        ).toBeNull();
      }
      const children = fixture.children.length;
      for (const route of answerRoutes)
        await expectUnknownEvents(await fixture.replay(saved.id, route));
      expect(fixture.children).toHaveLength(children);
      if (receipt === "full") {
        fixture.returnWitness();
        await fixture.publish();
      } else if (receipt === "partial") {
        fixture.returnWitness();
        await fixture.refuseReceipt("partial");
      }
      expect(
        fixture.model.db
          .query("SELECT active FROM issue_timeline_project_holds WHERE project = ?")
          .get(project)
      ).toEqual({ active: receipt === "full" ? 0 : 1 });
      const code = receipt === "full" ? "stale_generation" : "access_denied";
      for (const route of answerRoutes)
        await expectUnknownEvents(await fixture.replay(saved.id, route), code);
      expect(await readAskJob(await fixture.replay(open.id))).toEqual(open);
    } finally {
      fixture.model.close();
    }
  }
});

test.each(["other mark", "losing copy"] as const)(
  "withdrawal scope ignores a FORMER %s that the saved answer never copied",
  async (scenario) => {
    const fixture = await issueEventsService({
      withdrawProject: "FORMER",
      includeFormerPull: false,
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      if (scenario === "other mark") fixture.includeFormerPull();
      else fixture.includeFormerCopy("Losing copy from FORMER");
      await fixture.publish();
      const { db } = fixture.model;
      expect(
        db
          .query("SELECT project FROM issue_timeline_marker_projects WHERE id = ?")
          .all(demoEvent.id)
      ).toEqual([{ project: "DEMO" }]);
      const later = await fixture.completed(demoEventsQuestion);
      if (scenario === "other mark") {
        expectEventAnswer(later, [formerEvent, demoEvent], "FORMER pull opened, DEMO review");
      } else {
        expectEventAnswer(later, [demoEvent], "DEMO review");
      }
      await fixture.withdraw();
      const processes = fixture.children.length;
      expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
      expect(fixture.children).toHaveLength(processes);
      if (scenario === "other mark") await expectUnknownEvents(await fixture.replay(later.id));
      fixture.returnWitness();
      await fixture.publish();
      expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
      expect(fixture.children).toHaveLength(processes);
    } finally {
      fixture.model.close();
    }
  }
);

test.each(["identical", "changed"] as const)(
  "withdrawal scope refuses replay of a %s payload after origin recovery",
  async (payload) => {
    const fixture = await issueEventsService({
      withdrawProject: "FORMER",
      includeFormerPull: false,
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      if (payload === "changed") fixture.changeDemoLabel("Changed FORMER payload");
      fixture.publishDemoFromFormer();
      await fixture.publish();
      expect(
        fixture.model.db
          .query("SELECT project FROM issue_timeline_marker_projects WHERE id = ?")
          .get(demoEvent.id)
      ).toEqual({ project: "FORMER" });
      await fixture.withdraw();
      for (const route of answerRoutes)
        await expectUnknownEvents(await fixture.replay(saved.id, route));
      fixture.returnWitness();
      await fixture.publish();
      await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
    } finally {
      fixture.model.close();
    }
  }
);

test("withdrawal scope extends one active withdrawal to newly covered evidence", async () => {
  const fixture = await issueEventsService({ withdrawProject: "FORMER", includeFormerPull: false });
  try {
    const saved = await fixture.completed(demoEventsQuestion);
    fixture.publishDemoFromFormer();
    fixture.setOpenOrigin("DEMO");
    await fixture.publish();
    await fixture.withdraw();
    const { db } = fixture.model;
    const hold = () =>
      db
        .query(
          "SELECT withdrawal, active FROM issue_timeline_project_holds WHERE project = 'FORMER'"
        )
        .get();
    const first = hold();
    expect(first).toMatchObject({ active: 1, withdrawal: expect.any(String) });
    const later = await fixture.completed(openEventsQuestion);
    expectEventAnswer(later, [openEvent], "OPEN review");
    fixture.setOpenOrigin("FORMER");
    await fixture.publish();
    expect(
      db.query("SELECT project FROM issue_timeline_marker_projects WHERE id = ?").get(openEvent.id)
    ).toEqual({ project: "FORMER" });
    await expectUnknownEvents(await fixture.replay(later.id));
    fixture.setOpenOrigin("DEMO");
    fixture.publishDemoFromOriginal();
    await fixture.publish(true, ["FORMER"]);
    expect(hold()).toEqual(first);
    expect(
      db.query("SELECT 1 FROM issue_timeline_versions WHERE project = 'FORMER'").get()
    ).toBeNull();
    const processes = fixture.children.length;
    for (const route of answerRoutes) {
      await expectUnknownEvents(await fixture.replay(saved.id, route));
      await expectUnknownEvents(await fixture.replay(later.id, route, openEventsQuestion));
    }
    expect(fixture.children).toHaveLength(processes);
    fixture.returnWitness();
    await fixture.publish();
    await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
    await expectUnknownEvents(await fixture.replay(later.id), "stale_generation");
    expect(fixture.children).toHaveLength(processes);
  } finally {
    fixture.model.close();
  }
});

test.each(["restore", "re-attribute", "different identity"] as const)(
  "withdrawal scope distinguishes a fresh answer after exclusion when sources %s",
  async (next) => {
    const fixture = await issueEventsService({
      withdrawProject: "FORMER",
      includeFormerPull: false,
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      fixture.publishDemoFromFormer();
      await fixture.publish();
      await fixture.withdraw();
      fixture.publishDemoFromOriginal();
      await fixture.publish();
      const fresh = await fixture.completed(demoEventsQuestion);
      expectEventAnswer(fresh, [demoEvent], "DEMO review");
      const processes = fixture.children.length;
      await expectUnknownEvents(await fixture.replay(saved.id));
      expect(await readAskJob(await fixture.replay(fresh.id))).toEqual(fresh);
      expect(fixture.children).toHaveLength(processes);
      if (next === "re-attribute") {
        fixture.publishDemoFromFormer();
        await fixture.publish();
        for (const route of answerRoutes) {
          await expectUnknownEvents(await fixture.replay(saved.id, route));
          await expectUnknownEvents(await fixture.replay(fresh.id, route));
        }
        expect(fixture.children).toHaveLength(processes);
        return;
      }
      fixture.returnWitness();
      await fixture.publish();
      expect(await readAskJob(await fixture.replay(fresh.id))).toEqual(fresh);
      expect(fixture.children).toHaveLength(processes);
      if (next === "different identity") {
        const second = await fixture.completed(openEventsQuestion);
        fixture.setOpenOrigin("FORMER");
        await fixture.publish();
        await fixture.withdraw();
        await expectUnknownEvents(await fixture.replay(second.id));
        expect(await readAskJob(await fixture.replay(fresh.id))).toEqual(fresh);
      }
      await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
    } finally {
      fixture.model.close();
    }
  }
);

test.each(["newer publication", "hold then restore", "hold then omit", "verifier exits"] as const)(
  "withdrawal scope rejects a stale verifier after %s",
  async (change) => {
    const checked = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const fixture = await issueEventsService({
      withdrawProject: "FORMER",
      includeFormerPull: false,
      async beforeReplay() {
        checked.resolve();
        await release.promise;
      },
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      fixture.moveDemoToOpen(true);
      fixture.publishDemoFromFormer();
      await fixture.publish();
      const pending = fixture.replay(saved.id);
      await Promise.race([
        checked.promise,
        pending.then(() => {
          throw new Error("Replay did not start verification.");
        }),
      ]);
      if (change === "hold then restore" || change === "hold then omit") {
        await fixture.withdraw();
        await expectUnknownEvents(await fixture.replay(saved.id));
        fixture.returnWitness();
        if (change === "hold then omit") fixture.omitDemoEvent();
      }
      if (change === "verifier exits") {
        const child = fixture.children.at(-1);
        if (!child) throw new Error("Expected a running replay child.");
        child.kill("SIGKILL");
      } else {
        await fixture.publish();
      }
      expect(
        fixture.model.db
          .query("SELECT project FROM issue_timeline_project_holds WHERE active = 1")
          .all()
      ).toEqual([]);
      release.resolve();
      const stale = await pending;
      if (change === "hold then restore" || change === "hold then omit") {
        await expectUnknownEvents(stale, "stale_generation");
        await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
      } else {
        expect(stale.status).toBe(503);
        expect(stale.headers.get("Retry-After")).toBe("2");
        expect(errorSchema.parse(await stale.json()).error.code).toBe("busy");
        expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
      }
    } finally {
      release.resolve();
      fixture.model.close();
    }
  }
);

test.each(["held", "unwitnessed"] as const)(
  "withdrawal scope handles a present issue moved into a %s project",
  async (kind) => {
    const fixture = await issueEventsService({
      withdrawProject: "OPEN",
      missingWitnesses: kind === "unwitnessed" ? ["OPEN"] : [],
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      if (kind === "held") await fixture.withdraw();
      fixture.moveDemoToOpen();
      fixture.publishDemoFromOriginal();
      await fixture.publish();
      const { db } = fixture.model;
      expect(db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()).toEqual({
        project: "OPEN",
      });
      expect(db.query("SELECT id FROM markers WHERE id = ?").get(demoEvent.id)).toEqual({
        id: demoEvent.id,
      });
      expect(
        db.query("SELECT active FROM issue_timeline_project_holds WHERE project = 'OPEN'").get()
      ).toEqual(kind === "held" ? { active: 1 } : null);
      const processes = fixture.children.length;
      for (const route of answerRoutes)
        await expectUnknownEvents(
          await fixture.replay(saved.id, route),
          kind === "held" ? "access_denied" : "answer_visibility_unverified"
        );
      expect(fixture.children).toHaveLength(processes);
    } finally {
      fixture.model.close();
    }
  }
);

test("withdrawal scope covers a saved answer that copied zero events", async () => {
  const fixture = await issueEventsService();
  try {
    fixture.omitDemoEvent();
    fixture.omitOpenEvent();
    await fixture.publish();
    expect(fixture.model.db.query("SELECT count(*) AS n FROM markers").get()).toEqual({ n: 0 });
    const saved = await fixture.completed(mixedEventCountQuestion);
    expectEventAnswer(saved, [{ n: 0 }], "Recorded events: 0.");
    await fixture.withdraw();
    const processes = fixture.children.length;
    for (const route of answerRoutes)
      await expectUnknownEvents(await fixture.replay(saved.id, route, mixedEventCountQuestion));
    expect(fixture.children).toHaveLength(processes);
  } finally {
    fixture.model.close();
  }
});

test("Ask keeps a saved mixed zero count held when its named related issue moves back to a public project", async () => {
  const fixture = await issueEventsService({
    selectionQuery: issueEventsSelection.replace("related=OPEN-1", "related=OPEN-2"),
  });
  try {
    fixture.omitDemoEvent();
    fixture.omitOpenEvent();
    await fixture.publish();
    const related = fixture.model.db.query("SELECT project FROM issues WHERE issue_key = 'OPEN-2'");
    expect(related.get()).toBeNull();
    const saved = await fixture.completed(demoEventCountQuestion);
    expectEventAnswer(saved, [{ n: 0 }], "Recorded events: 0.");
    fixture.setOpenRelatedProject("OPEN");
    await fixture.publish(true, ["OPEN"]);
    expect(related.get()).toEqual({ project: "OPEN" });
    const processes = fixture.children.length;
    for (const route of answerRoutes)
      await expectUnknownEvents(await fixture.replay(saved.id, route, demoEventCountQuestion));
    expect(fixture.children).toHaveLength(processes);

    fixture.setOpenRelatedProject(null);
    await fixture.publish(true, ["OPEN"]);
    expect(related.get()).toBeNull();
    const activeArchive = fixture.model.db.query(
      `SELECT a.withdrawal, a.sequence FROM issue_timeline_withdrawal_scope a
       JOIN issue_timeline_project_holds h USING (project, withdrawal)
       WHERE a.issue_key = 'OPEN-2' AND a.mark_id = '' AND h.active = 1`
    );
    const held = activeArchive.get();
    expect(held).toMatchObject({ withdrawal: expect.any(String), sequence: expect.any(Number) });
    for (const route of answerRoutes)
      await expectUnknownEvents(await fixture.replay(saved.id, route, demoEventCountQuestion));
    expect(fixture.children).toHaveLength(processes);
    const fresh = await fixture.completed(mixedEventCountQuestion);
    expect(fresh).toMatchObject({ status: "failed", error: { code: "access_denied" } });
    expect(fresh).not.toHaveProperty("answer");

    fixture.setOpenRelatedProject("DEMO");
    await fixture.publish(true, ["OPEN"]);
    expect(related.get()).toEqual({ project: "DEMO" });
    expect(activeArchive.get()).toEqual(held);
    const beforeReplay = fixture.children.length;
    for (const route of answerRoutes)
      await expectUnknownEvents(await fixture.replay(saved.id, route, demoEventCountQuestion));
    expect(fixture.children).toHaveLength(beforeReplay);
  } finally {
    fixture.model.close();
  }
});

test.each([
  ["named", issueEventsSelection.replace("related=OPEN-1", "related=OPEN-2")],
  ["resolved", issueEventsSelection.replace("root=DEMO-1&related=OPEN-1", "project=DEMO")],
])(
  "a fresh Ask refuses a %s issue with an active archived hold in another project",
  async (_, selectionQuery) => {
    const fixture = await issueEventsService({ selectionQuery });
    try {
      fixture.omitDemoEvent();
      fixture.omitOpenEvent();
      fixture.setOpenRelatedProject("OPEN");
      await fixture.publish(true, ["OPEN"]);
      fixture.setOpenRelatedProject("DEMO");
      await fixture.publish(true, ["OPEN"]);
      const { db } = fixture.model;
      expect(db.query("SELECT project FROM issues WHERE issue_key = 'OPEN-2'").get()).toEqual({
        project: "DEMO",
      });
      expect(
        db
          .query(
            `SELECT a.project, h.active FROM issue_timeline_withdrawal_scope a
           JOIN issue_timeline_project_holds h USING (project, withdrawal)
           WHERE a.issue_key = 'OPEN-2' AND a.mark_id = ''`
          )
          .get()
      ).toEqual({ project: "OPEN", active: 1 });
      const children = fixture.children.length;
      const fresh = await fixture.completed(mixedEventCountQuestion);
      expect(fresh).toMatchObject({ status: "failed", error: { code: "access_denied" } });
      expect(fresh).not.toHaveProperty("answer");
      expect(fixture.children).toHaveLength(children + 1);

      await fixture.publish();
      expectEventAnswer(
        await fixture.completed(mixedEventCountQuestion),
        [{ n: 0 }],
        "Recorded events: 0."
      );
    } finally {
      fixture.model.close();
    }
  }
);

test("Ask withholds the deterministic Dispatch event read and replay under a hold", async () => {
  const fixture = await issueEventsService({ includeDispatch: true });
  const investigation = "Investigate DEMO-1.";
  const evidence = "Show the evidence.";
  try {
    const prior = await fixture.completed(investigation, { mode: "scoped" });
    const saved = await fixture.completed(evidence, { mode: "scoped", previous: prior.id });
    expect(saved).toMatchObject({ status: "complete", answer: { kind: "verified" } });
    if (saved.status !== "complete") throw new Error("The fixture needs a Dispatch answer.");
    expect(
      saved.answer.queries.find(({ source }) => source === "Activity snapshot: Dispatch events")
    ).toMatchObject({ rows: [{ id: "dispatch-note", label: "Dispatch fixture", total: 1 }] });

    await fixture.withdraw();
    expect(
      fixture.model.db.query("SELECT id FROM markers WHERE id = 'dispatch-note'").get()
    ).toEqual({ id: "dispatch-note" });
    const processes = fixture.children.length;
    for (const route of answerRoutes)
      await expectUnknownEvents(await fixture.replay(saved.id, route, evidence));
    expect(fixture.children).toHaveLength(processes);
    const fresh = await fixture.completed(investigation, { mode: "scoped" });
    expect(fresh).toMatchObject({ status: "failed", error: { code: "access_denied" } });
    expect(fresh).not.toHaveProperty("answer");
  } finally {
    fixture.model.close();
  }
});

test("Ask can replay Dispatch events while an origin of unread Pull events is held", async () => {
  const fixture = await issueEventsService({ includeDispatch: true, withdrawProject: "FORMER" });
  try {
    const saved = await fixture.completed("Investigate DEMO-1.", { mode: "scoped" });
    expect(saved.status).toBe("complete");
    if (saved.status !== "complete") throw new Error("The fixture needs a Dispatch answer.");
    expect(
      saved.answer.queries.find(({ source }) => source === "Activity snapshot: Dispatch events")
    ).toMatchObject({ rows: [{ id: "dispatch-note" }] });
    await fixture.withdraw();
    expect(
      fixture.model.db
        .query(
          `SELECT 1 FROM issue_timeline_withdrawal_scope a
         JOIN issue_timeline_project_holds h USING (project, withdrawal)
         WHERE a.issue_key = 'DEMO-1' AND a.mark_id = ? AND h.active = 1`
        )
        .get(formerEvent.id)
    ).not.toBeNull();
    const processes = fixture.children.length;
    expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
    expect(fixture.children).toHaveLength(processes);
  } finally {
    fixture.model.close();
  }
});

test.each(["moved", "own project", "unrelated project"] as const)(
  "a zero-event answer checks the selected issue during a hold (%s)",
  async (scope) => {
    const project = scope === "own project" ? "DEMO" : "OPEN";
    const fixture = await issueEventsService({ withdrawProject: project });
    try {
      fixture.omitDemoEvent();
      await fixture.publish();
      const saved = await fixture.completed(demoEventCountQuestion);
      expectEventAnswer(saved, [{ n: 0 }], "Recorded events: 0.");
      await fixture.withdraw();
      if (scope === "moved") {
        fixture.moveDemoToOpen();
        await fixture.publish();
      }
      const { db } = fixture.model;
      expect(db.query("SELECT project FROM issues WHERE issue_key = 'DEMO-1'").get()).toEqual({
        project: scope === "moved" ? "OPEN" : "DEMO",
      });
      expect(
        db.query("SELECT active FROM issue_timeline_project_holds WHERE project = ?").get(project)
      ).toEqual({ active: 1 });
      const processes = fixture.children.length;
      for (const route of answerRoutes) {
        if (scope !== "unrelated project") {
          await expectUnknownEvents(await fixture.replay(saved.id, route, demoEventCountQuestion));
        } else if (route === "previous") {
          const followup = await fixture.completed(demoEventCountQuestion, { previous: saved.id });
          expectEventAnswer(followup, [{ n: 0 }], "Recorded events: 0.");
        } else {
          expect(await readAskJob(await fixture.replay(saved.id, route))).toEqual(saved);
        }
      }
      expect(fixture.children).toHaveLength(processes + (scope === "unrelated project" ? 1 : 0));
    } finally {
      fixture.model.close();
    }
  }
);

test.each([
  { kind: "project-wide", filter: "project=EMPTY" },
  { kind: "all projects", filter: "scope=all" },
])("a $kind zero-event answer checks a held project with no issues", async ({ filter }) => {
  const fixture = await issueEventsService({
    selectionQuery: `${filter}&from=2025-02-13T00:00:00Z&to=2025-02-14T00:00:00Z`,
  });
  try {
    fixture.omitDemoEvent();
    fixture.omitOpenEvent();
    await fixture.publish();
    const { db } = fixture.model;
    expect(db.query("SELECT count(*) AS n FROM issues WHERE project = 'EMPTY'").get()).toEqual({
      n: 0,
    });
    const saved = await fixture.completed(mixedEventCountQuestion);
    expectEventAnswer(saved, [{ n: 0 }], "Recorded events: 0.");
    await fixture.publish(true, ["EMPTY"]);
    expect(
      db.query("SELECT active FROM issue_timeline_project_holds WHERE project = 'EMPTY'").get()
    ).toEqual({ active: 1 });
    const processes = fixture.children.length;
    for (const route of answerRoutes)
      await expectUnknownEvents(await fixture.replay(saved.id, route, mixedEventCountQuestion));
    expect(fixture.children).toHaveLength(processes);
    if (filter === "scope=all") {
      const fresh = await fixture.completed(mixedEventCountQuestion);
      expectEventAnswer(fresh, [{ n: 0 }], "Recorded events: 0.");
    }
  } finally {
    fixture.model.close();
  }
});

test("Ask refuses a saved zero-event answer with no identifiable issue or project", async () => {
  const fixture = await issueEventsService({
    selectionQuery: "root=EMPTY-1&from=2025-02-13T00:00:00Z&to=2025-02-14T00:00:00Z",
    onRows: async (rows) => {
      expect(rows).toEqual([{ n: 0 }]);
    },
  });
  try {
    const { id, exited } = await fixture.start(mixedEventCountQuestion);
    await exited;
    const processes = fixture.children.length;
    for (const route of answerRoutes) {
      const response = await fixture.replay(id, route, mixedEventCountQuestion);
      expect(response.status).toBe(409);
      const body = await response.text();
      expect(errorSchema.parse(JSON.parse(body)).error.code).toBe("answer_scope_unverified");
      expect(body).not.toContain("Recorded events:");
    }
    expect(fixture.children).toHaveLength(processes);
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
      await expectUnknownEvents(await fixture.replay(saved.id), "stale_generation");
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
    const saved = await fixture.completed(demoEventCountQuestion);
    expectEventAnswer(saved, [{ n: 1 }], "Recorded events: 1.");
    fixture.moveDemoToOpen(true);
    await fixture.publish();
    expect(await readAskJob(await fixture.replay(saved.id))).toEqual(saved);
    fixture.omitDemoEvent();
    await fixture.publish();
    expectEventAnswer(
      await fixture.completed(demoEventCountQuestion),
      [{ n: 0 }],
      "Recorded events: 0."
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
    fixture.moveDemoToOpen(true);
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

// Fails if status or cancel serves a saved answer when a hold that withholds a session it shows
// lands while the read replays its evidence: the shown sessions are checked again after the
// replay. Before the read, the same check refuses with no replay; with nothing withheld, the
// replay serves the answer.
for (const route of ["status", "cancel"] as const)
  test(`${route} of a saved answer checks the sessions it shows again after the evidence replay`, async () => {
    const checked = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const fixture = await issueEventsService({
      async beforeReplay() {
        checked.resolve();
        await release.promise;
      },
    });
    const answer = async (response: Response) => ({
      status: response.status,
      code: JSON.parse(await response.text()).error?.code,
    });
    try {
      const saved = await fixture.completed(demoEventsQuestion);
      fixture.moveDemoToOpen(true);
      await fixture.publish();
      const children = fixture.children.length;
      fixture.withholdShown(true);
      expect(await answer(await fixture.replay(saved.id, route))).toEqual({
        status: 409,
        code: "stale_generation",
      });
      expect(fixture.children.length).toBe(children);
      fixture.withholdShown(false);
      const raced = fixture.replay(saved.id, route);
      await checked.promise;
      expect(fixture.children.length).toBe(children + 1);
      fixture.withholdShown(true);
      release.resolve();
      expect(await answer(await raced)).toEqual({ status: 409, code: "stale_generation" });
      fixture.withholdShown(false);
      expect(await answer(await fixture.replay(saved.id, route))).toEqual({
        status: 200,
        code: undefined,
      });
      expect(fixture.children.length).toBe(children + 2);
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
    fixture.moveDemoToOpen(true);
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
      started: Promise.resolve(1),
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

test("a child that becomes ready after cancel cannot start the question", async () => {
  const launching = Promise.withResolvers<number>();
  const exited = Promise.withResolvers<number>();
  const updates = Promise.withResolvers<(message: unknown) => void>();
  const runs: unknown[] = [];
  const handle = createHandler(
    mainRoutes({
      issueTimelineVisibility() {
        throw new Error("Cancelling a pending launch does not read saved answer visibility.");
      },
      spawnSurface(_name, receive) {
        updates.resolve(receive);
        return {
          started: launching.promise,
          exited: exited.promise,
          residentBytes: () => undefined,
          send: (message) => runs.push(message),
          kill: () => exited.resolve(137),
        };
      },
    })
  );
  const response = await handle(request(`?${selection}`, alice, { question: "What happened?" }));
  const { id } = askJobSchema.parse(await response.json());
  await handle(request(`/cancel?id=${id}`, alice, {}));
  launching.resolve(1);
  (await updates.promise)({ type: "ready" });
  expect(runs).toEqual([]);
  expect(await status(handle, id)).toMatchObject({ id, status: "cancelled" });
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

/** An answer that reads nothing, so it records no read proof, as an experiment-scope answer. */
function unreadAnswer(run: Parameters<typeof runQuery>[0]) {
  return {
    kind: "verified" as const,
    text: "Fixture answer from a withdrawn scope",
    receipt: {
      scope: run.selection.scope,
      window,
      label: "Fixture",
      generation: "fixture",
      publishedAt: new Date(time).toISOString(),
      coverage: [
        {
          source: "read model",
          host: null,
          through: null,
          state: "unknown" as const,
          detail: null,
        },
      ],
      refreshError: null,
    },
    focus: null,
    queries: [],
    links: [],
  };
}

// Fails if status, cancel or a follow-up serves a saved answer that recorded no read proof, as an
// experiment-scope answer does, after a hold covers its scope.
test("a saved answer without a read proof is refused once a hold covers its scope", async () => {
  const { handle, holdScope } = await service(async (run) => unreadAnswer(run));
  const { id } = askJobSchema.parse(
    await (await handle(request(`?${selection}`, alice, { question: "What happened?" }))).json()
  );
  expect((await settle(handle, id)).status).toBe("complete");
  holdScope(true);
  const reads = [
    await handle(request(`/status?id=${id}`, alice)),
    await handle(request(`/cancel?id=${id}`, alice, {})),
    await handle(request(`?${selection}`, alice, { question: "And then?", previous: id })),
  ];
  for (const response of reads) {
    const text = await response.text();
    expect({ status: response.status, code: JSON.parse(text).error?.code }).toEqual({
      status: 403,
      code: "access_denied",
    });
    expect(text).not.toContain("withdrawn scope");
  }
  // The wire value that the agent guide and the OpenAPI document name.
  holdScope("unreadable");
  const unread = await handle(request(`/status?id=${id}`, alice));
  expect({ status: unread.status, code: (await unread.json()).error?.code }).toEqual({
    status: 503,
    code: "access_unverified",
  });
  holdScope(false);
  expect((await status(handle, id)).status).toBe("complete");
});

// Fails if a question whose scope a hold covers while it runs still ends with its answer. The
// status read is kept as the route answers it, so an answer that the saved check then refuses
// fails here too, at this test's own assertion.
test("a question that a hold covers while it runs ends with access_denied", async () => {
  const release = Promise.withResolvers<void>();
  const reading = Promise.withResolvers<void>();
  const { handle, holdScope } = await service(async (run) => {
    run.onReading();
    reading.resolve();
    await release.promise;
    return unreadAnswer(run);
  });
  const { id } = askJobSchema.parse(
    await (await handle(request(`?${selection}`, alice, { question: "What happened?" }))).json()
  );
  await reading.promise;
  holdScope(true);
  release.resolve();
  let ended: { status: number; job: unknown } = { status: 0, job: undefined };
  for (let reads = 0; reads < 50; reads++) {
    const response = await handle(request(`/status?id=${id}`, alice));
    ended = { status: response.status, job: await response.json() };
    const job = askJobSchema.safeParse(ended.job);
    if (!job.success || (job.data.status !== "planning" && job.data.status !== "reading")) break;
    await Promise.resolve();
  }
  expect(ended).toMatchObject({
    status: 200,
    job: { status: "failed", error: { code: "access_denied" } },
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
        withdrawalSequence: 0,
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

// Fails if an answer that shows more sessions than the limit lists them all, keeps a snapshot other
// than its first read of the model, or ends without saying what it shows when no model read gave a
// snapshot.
test("an answer past the shown-session limit keeps its first model read's revision and generation", () => {
  const first = { revision: "first-revision", generation: "first-generation" };
  const under = shownCollector(2);
  under.add([{ host: "alpha", sessionId: "one" }]);
  under.add([{ host: "alpha", sessionId: "one" }], first);
  under.add([{ host: "alpha", sessionId: "two" }], { revision: "later", generation: "later" });
  expect(under.result()).toEqual({
    sessions: [
      ["alpha", "one"],
      ["alpha", "two"],
    ],
  });
  const over = shownCollector(2);
  over.add([{ host: "alpha", sessionId: "one" }]);
  over.add(
    [
      { host: "alpha", sessionId: "two" },
      { host: "alpha", sessionId: "three" },
    ],
    first
  );
  over.add([{ host: "alpha", sessionId: "four" }], { revision: "later", generation: "later" });
  expect(over.result()).toEqual(first);
  const unknown = shownCollector(1);
  unknown.add([
    { host: "alpha", sessionId: "one" },
    { host: "alpha", sessionId: "two" },
  ]);
  expect(() => unknown.result()).toThrow("Ask could not record what this answer shows.");
});
