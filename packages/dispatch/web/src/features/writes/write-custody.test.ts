import { expect, jest, spyOn, test } from "bun:test";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { type KeptTab, keptTab, keyMinted, memoryFiles } from "../../__tests__/kept-sends-harness";
import {
  ApiError,
  agentMessageRequest,
  api,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import type { BroadcastRequest } from "../agents/broadcast-plan";
import { broadcastWrite } from "../agents/broadcast-queue";
import { composerSend, INBOX_COMPOSE_COMMENT_KEY } from "../conversation/held-sends";
import { request as issueComment, signedIn } from "../conversation/held-sends-fixture";
import { sendAttempt } from "../conversation/send-request";
import { composeBroadcast } from "../inbox/compose-broadcast-kind";
import { createDraftStore, type DraftStore } from "../inbox/draft-store";
import { SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { plainWrite, Writes, writeDraft } from "./write-store";

type Surface = "search" | "broadcast" | "issue comment";
type Action =
  | "save draft"
  | "another message"
  | "send"
  | "capture"
  | "refuse"
  | "retire"
  | "stop"
  | "stop after wall clock moves back"
  | "step wall clock backward"
  | "same-key retry"
  | "close"
  | "reload"
  | "just inside replay age"
  | "just outside replay age"
  | "fail next save"
  | "fail all saves"
  | "allow saves"
  | "discard"
  | "sign out"
  | "accept";

const login = "alice";
const draftName = (key: string) => `custody-test:${key}`;
const retired = () => new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" });
const refused = () => new ApiError(422, { code: "MESSAGE_REFUSED", error: "Send refused" });

function wordsOf(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null || !("body" in body)) return undefined;
  return typeof body.body === "string" ? body.body : undefined;
}

function copyStorage(source: Storage, destination: Storage) {
  for (let index = 0; index < source.length; index += 1) {
    const name = source.key(index);
    if (name === null) continue;
    const value = source.getItem(name);
    if (value !== null) destination.setItem(name, value);
  }
}

function start(
  writes: Writes,
  surface: Surface,
  key: string,
  body: string,
  drafts: DraftStore,
  open: () => boolean,
  takesPlaceOf?: number
) {
  switch (surface) {
    case "broadcast": {
      const input: BroadcastRequest = {
        body,
        delivery: "aside",
        session_ids: ["planner", "editor"],
      };
      return writes.run({
        ...broadcastWrite({ key, input }),
        detail: { input },
        inline: true,
        kind: composeBroadcast,
        takesPlaceOf,
      });
    }
    case "issue comment": {
      const request = { ...issueComment, draft: { body, replacement: "" }, sendKey: key };
      return writes.run({
        detail: {
          draft: { ask: request.ask, draft: request.draft },
          mutationKey: INBOX_COMPOSE_COMMENT_KEY,
          request,
          rowKey: key,
        },
        inline: true,
        key,
        kind: composerSend,
        label: "Issue comment",
        method: "POST",
        presentation: "composer",
        takesPlaceOf,
        write: sendAttempt(request),
      });
    }
    case "search":
      return writes.run({
        detail: null,
        inline: true,
        key,
        kind: plainWrite,
        issue: "CORE-1",
        label: `“${body}” to the agent on CORE-1`,
        method: "POST",
        presentation: "indicator",
        recovery: {
          keepRefusedDraft: () => open() && drafts.setIfKept(draftName(key), () => body),
          onRequestKept: () => drafts.set(draftName(key), ""),
        },
        takesPlaceOf,
        write: (bounds) =>
          api.send(agentMessageRequest("planner", { body, delivery: "aside" }), bounds),
      });
  }
}

interface Flight {
  readonly request: WriteRequest;
  readonly bounds: WriteBounds;
  readonly answer: ReturnType<typeof Promise.withResolvers<unknown>>;
}

interface TextInCustody {
  readonly body: string;
  readonly key: string;
  saved: boolean;
  settled: boolean;
  stopped: boolean;
}

async function exercise(
  surface: Surface,
  seed: number,
  actions: readonly Action[],
  focus?: "partial" | "stop"
) {
  const coverage = { firstSaveFailed: false, movedClockBack: false, savedSeveralTexts: false };
  await onFakeClock(async () => {
    const started = Date.now();
    const texts: TextInCustody[] = [];
    function anotherText(): TextInCustody {
      const index = texts.length;
      const text = {
        body: `Deliberate ${surface} text ${index + 1} for seed ${seed}`,
        key: keyMinted(started + index),
        saved: false,
        settled: false,
        stopped: false,
      };
      texts.push(text);
      return text;
    }
    let active = anotherText();
    const trace: Action[] = [];
    let saves = 0;
    const tabs: KeptTab[] = [];
    const flights = new Map<string, Flight>();
    let fail = 0;
    let open = true;
    let signedOut = false;
    let probing = false;
    const recovered = new Set<string>();
    const posts: { body: string; key: string }[] = [];
    const probeAnswers: (() => void)[] = [];
    const network = spyOn(api, "send").mockImplementation((request, bounds) => {
      if (probing) {
        const found = wordsOf(request.body);
        if (found !== undefined) {
          recovered.add(found);
          posts.push({ body: found, key: bounds.key });
        }
        bounds.sent?.(request);
        const pending = Promise.withResolvers<null>();
        probeAnswers.push(() => pending.resolve(null));
        return pending.promise as never;
      }
      const answer = Promise.withResolvers<unknown>();
      flights.set(bounds.key, { answer, bounds, request });
      return answer.promise as never;
    });
    function makeTab(previous?: Storage) {
      const tab = keptTab();
      tabs.push(tab);
      if (previous !== undefined) copyStorage(previous, tab.storage);
      const setItem = tab.storage.setItem;
      tab.storage.setItem = (name, value) => {
        saves += 1;
        if (fail > 0) {
          if (saves === 1) coverage.firstSaveFailed = true;
          fail -= 1;
          throw new DOMException("Storage is full", "QuotaExceededError");
        }
        setItem(name, value);
        const record = JSON.parse(value);
        for (const text of texts) {
          if (
            record.text === text.body ||
            record.request?.body?.body === text.body ||
            record.label === `“${text.body}” to the agent on CORE-1` ||
            record.detail?.input?.body === text.body ||
            record.detail?.draft?.draft?.body === text.body
          ) {
            text.saved = true;
          }
        }
      };
      const drafts = createDraftStore("unsent", tab.storage);
      drafts.signedIn(login);
      return { tab, drafts, writes: new Writes(signedIn(), tab.page(), memoryFiles()) };
    }
    let page = makeTab();

    async function completeProbePosts() {
      while (probeAnswers.length > 0) {
        for (const accept of probeAnswers.splice(0)) accept();
        await settle();
      }
    }

    async function check(replay?: "once" | "manual") {
      const owed = texts.filter((text) => text.saved && !text.settled);
      if (owed.length === 0) return;
      const snapshot = keptTab();
      copyStorage(page.tab.storage, snapshot.storage);
      const drafts = createDraftStore("unsent", snapshot.storage);
      drafts.signedIn(login);
      const writes = new Writes(signedIn(), snapshot.page(), memoryFiles());
      recovered.clear();
      posts.length = 0;
      probing = true;
      try {
        writes.resume(login);
        await settle();
        await completeProbePosts();
        const automatic = [...posts];
        for (const write of writes.rows()) {
          const captured = wordsOf(writes.requestOf(write.id)?.body);
          if (captured !== undefined) recovered.add(captured);
          const draft = writeDraft(write);
          if (draft !== undefined) recovered.add(draft);
          if (write.status === "refused") writes.retry(write.id);
          await settle();
          await completeProbePosts();
        }
        await settle();
        const history = `${surface}, seed ${seed}: ${trace.join(" → ")}`;
        for (const text of owed) {
          expect(
            drafts.read(draftName(text.key)) === text.body || recovered.has(text.body),
            `recoverable text ${text.body}: ${history}`
          ).toBe(true);
          const autoKeys = automatic
            .filter((post) => post.body === text.body || post.key === text.key)
            .map((post) => post.key);
          if (text.stopped || (text === active && replay === "manual")) {
            expect(autoKeys, `no automatic POST for ${text.body}: ${history}`).toEqual([]);
          } else if (text === active && replay === "once") {
            expect(autoKeys, `one automatic POST under the original key: ${history}`).toEqual([
              text.key,
            ]);
          }
        }
      } finally {
        probing = false;
        snapshot.close();
      }
    }

    try {
      for (const action of actions) {
        trace.push(action);
        const { key, body } = active;
        const row = page.writes.rows().find((write) => write.key === key);
        const flight = flights.get(key);
        const out = row !== undefined && row.status !== "refused" && row.status !== "made";
        switch (action) {
          case "save draft":
            if (surface === "search" && open && !out && !active.settled && !signedOut) {
              page.drafts.set(draftName(key), body);
            }
            break;
          case "another message":
            if (!out && !signedOut && texts.length < 3) active = anotherText();
            break;
          case "send":
          case "same-key retry":
            if (
              signedOut ||
              active.settled ||
              out ||
              (action === "same-key retry" && row?.status !== "refused")
            )
              break;
            active.stopped = false;
            void start(page.writes, surface, key, body, page.drafts, () => open, row?.id).catch(
              () => {}
            );
            break;
          case "capture":
            if (out && flight !== undefined) flight.bounds.sent?.(flight.request);
            break;
          case "refuse":
          case "retire":
            if (!out || flight === undefined) break;
            flight.answer.reject(action === "retire" ? retired() : refused());
            flights.delete(key);
            break;
          case "stop":
          case "stop after wall clock moves back":
            if (!out || flight === undefined) break;
            jest.advanceTimersByTime(SEND_DEADLINE_MS);
            if (action === "stop after wall clock moves back") {
              coverage.movedClockBack = true;
              jest.setSystemTime(Date.now() - (1 + ((seed - 1) % 7)));
            }
            if (row === undefined || !page.writes.stop(row.id)) break;
            active.stopped = true;
            flight.answer.reject(new SendStoppedError());
            flights.delete(key);
            break;
          case "step wall clock backward":
            coverage.movedClockBack = true;
            jest.setSystemTime(Date.now() - (1 + (seed % 43_000)));
            break;
          case "close":
            open = false;
            break;
          case "reload": {
            if (focus === "partial") {
              expect(page.tab.kept(key)).toMatchObject({
                label: `“${body}” to the agent on CORE-1`,
                request: null,
              });
            }
            const previous = page;
            page = makeTab(previous.tab.storage);
            previous.writes.clear();
            previous.tab.close();
            flights.clear();
            open = true;
            page.writes.resume(login);
            break;
          }
          case "fail next save":
            fail = 1;
            break;
          case "just inside replay age":
            jest.advanceTimersByTime(SEND_DEADLINE_MS - 1);
            break;
          case "just outside replay age":
            jest.advanceTimersByTime(SEND_DEADLINE_MS + 1);
            break;
          case "fail all saves":
            if (focus === "stop") {
              expect(page.tab.kept(key)).toMatchObject({ request: { body: { body } } });
            }
            fail = Number.POSITIVE_INFINITY;
            break;
          case "allow saves":
            fail = 0;
            break;
          case "discard":
            if (row?.status === "refused" && page.writes.discard(row.id)) active.settled = true;
            break;
          case "sign out":
            page.writes.signedOut(login);
            page.drafts.signedOut(login);
            for (const text of texts) text.settled = true;
            signedOut = true;
            break;
          case "accept":
            if (!out || flight === undefined) break;
            flight.answer.resolve(null);
            active.settled = true;
            flights.delete(key);
            break;
        }
        await settle();
        const replay =
          action === "just inside replay age"
            ? "once"
            : action === "just outside replay age"
              ? "manual"
              : undefined;
        if (
          focus === undefined ||
          action === "reload" ||
          action === "stop after wall clock moves back"
        ) {
          await check(focus === "partial" ? "manual" : replay);
        }
      }
      coverage.savedSeveralTexts = texts.filter((text) => text.saved).length > 1;
      if (focus !== undefined) expect(active.saved).toBe(true);
      if (focus === "stop") expect(active.stopped).toBe(true);
    } finally {
      network.mockRestore();
      for (const tab of tabs) tab.close();
    }
  });
  return coverage;
}

const probes: { name: string; surface: Surface; actions: readonly Action[] }[] = [
  {
    name: "same-key retry before request capture",
    surface: "search",
    actions: ["save draft", "send", "capture", "close", "stop", "same-key retry", "reload"],
  },
  {
    name: "Stop while both updates fail",
    surface: "search",
    actions: ["save draft", "send", "capture", "close", "fail all saves", "stop", "reload"],
  },
  {
    name: "retired multi-recipient broadcast",
    surface: "broadcast",
    actions: ["send", "capture", "retire", "close", "reload"],
  },
  {
    name: "retired multi-recipient issue comment",
    surface: "issue comment",
    actions: ["send", "capture", "retire", "close", "reload"],
  },
];

test.each(probes)("body custody after $name", ({ surface, actions }) =>
  exercise(surface, 0, actions)
);

test("Stop applies to the earlier wire body while same-key capture is still pending", () =>
  exercise("broadcast", 91, ["send", "capture", "retire", "same-key retry", "stop"]));

test("an interrupted send just inside the Stop deadline replays once", () =>
  exercise("search", 0, ["send", "capture", "just inside replay age"]));

test("an interrupted send just outside the Stop deadline waits for Retry", () =>
  exercise("search", 0, ["send", "capture", "just outside replay age"]));

test("generated Search drafts survive when the saved label is the only durable copy", async () => {
  for (let seed = 1; seed <= 32; seed += 1) {
    await exercise(
      "search",
      seed,
      ["send", "fail all saves", "capture", "retire", "allow saves", "reload"],
      "partial"
    );
  }
});

test("a rollback reader restores the only compact Search copy without posting", () => {
  const text = "  Keep this exact Search text  ";
  const pressedAt = Date.now();
  const key = keyMinted(pressedAt);
  const tab = keptTab();
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: null,
      detail: null,
      issue: "CORE-1",
      key,
      keyed: true,
      kind: "write",
      label: `“${text}” to the agent on CORE-1`,
      login,
      presentation: "indicator",
      pressedAt,
      request: null,
      sent: false,
      state: { status: "sending" },
      target: null,
      version: 1,
    })
  );
  const writes = new Writes(signedIn(), tab.page(), memoryFiles());
  const post = spyOn(api, "send");
  try {
    expect(tab.kept(key)).toMatchObject({ request: null });
    writes.resume(login);
    expect(writes.rows().map(writeDraft)).toEqual([text]);
    expect(tab.kept(key)).toMatchObject({ label: `“${text}” to the agent on CORE-1` });
    expect(post).not.toHaveBeenCalled();
  } finally {
    post.mockRestore();
    writes.clear();
    tab.close();
  }
});

test("generated stopped Sends do not replay after a backward wall clock step", async () => {
  for (let seed = 1; seed <= 32; seed += 1) {
    await exercise(
      seed % 2 === 0 ? "broadcast" : "search",
      seed,
      [
        "fail next save",
        "send",
        "capture",
        "fail all saves",
        "stop after wall clock moves back",
        "allow saves",
        "reload",
      ],
      "stop"
    );
  }
});

test("a later Send cannot stand in for the earlier saved text", () =>
  exercise("broadcast", 1, [
    "fail next save",
    "send",
    "capture",
    "retire",
    "another message",
    "send",
    "capture",
    "accept",
    "reload",
  ]));

test("reloading ends the old page's first-save attempts", () =>
  exercise("broadcast", 13882, [
    "fail all saves",
    "send",
    "reload",
    "allow saves",
    "another message",
    "send",
    "stop after wall clock moves back",
  ]));

const choices: readonly Action[] = [
  "another message",
  "send",
  "capture",
  "refuse",
  "retire",
  "stop",
  "stop after wall clock moves back",
  "step wall clock backward",
  "same-key retry",
  "close",
  "reload",
  "fail next save",
  "fail all saves",
  "allow saves",
  "allow saves",
  "discard",
  "sign out",
  "accept",
];

function sequence(seed: number): Action[] {
  let state = seed;
  return Array.from({ length: 24 }, () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    const choice = choices[state % choices.length];
    if (choice === undefined) throw new Error("No action at the sampled index");
    return choice;
  });
}

test("body custody across seeded write, reload, and storage-fault sequences", async () => {
  const surfaces: readonly Surface[] = ["search", "broadcast", "issue comment"];
  const seeds = Number(process.env.DISPATCH_CUSTODY_SEEDS ?? 512);
  expect(Number.isSafeInteger(seeds) && seeds >= 512).toBe(true);
  const counts = { firstSaveFailed: 0, movedClockBack: 0, savedSeveralTexts: 0 };
  for (let seed = 1; seed <= seeds; seed += 1) {
    const surface = surfaces[seed % surfaces.length];
    if (surface === undefined) throw new Error("No surface at the sampled index");
    const coverage = await exercise(surface, seed, sequence(seed));
    if (coverage.firstSaveFailed) counts.firstSaveFailed += 1;
    if (coverage.movedClockBack) counts.movedClockBack += 1;
    if (coverage.savedSeveralTexts) counts.savedSeveralTexts += 1;
  }
  expect(counts.firstSaveFailed).toBeGreaterThan(0);
  expect(counts.movedClockBack).toBeGreaterThan(0);
  expect(counts.savedSeveralTexts).toBeGreaterThan(0);
  if (process.env.DISPATCH_CUSTODY_SEEDS !== undefined) console.info({ seeds, ...counts });
});
