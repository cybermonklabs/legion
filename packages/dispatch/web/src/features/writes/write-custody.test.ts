import { expect, jest, type Mock, spyOn, test } from "bun:test";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { type KeptTab, keptTab, keyMinted, memoryFiles } from "../../__tests__/kept-sends-harness";
import { ApiError, api, type WriteBounds, type WriteRequest } from "../../api/client";
import * as sendKeys from "../../lib/send-key";
import type { BroadcastRequest } from "../agents/broadcast-plan";
import { broadcastWrite } from "../agents/broadcast-queue";
import { composerSend, INBOX_COMPOSE_COMMENT_KEY } from "../conversation/held-sends";
import { request as issueComment, signedIn } from "../conversation/held-sends-fixture";
import { sendAttempt } from "../conversation/send-request";
import { composeBroadcast } from "../inbox/compose-broadcast-kind";
import { createDraftStore, type DraftStore } from "../inbox/draft-store";
import { sendToAgent } from "../search/send-to-agent";
import { SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { Writes, writeDraft } from "./write-store";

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
const refusedDraftName = (key: string) => `custody-test-refused:${key}`;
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
  draft: string,
  drafts: DraftStore,
  open: () => boolean,
  takesPlaceOf?: number
) {
  const body = draft;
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
    case "search": {
      const mint = spyOn(sendKeys, "newSendKey").mockReturnValueOnce(key);
      try {
        return sendToAgent(
          writes,
          { block: undefined, issue: "CORE-1", session: "planner", words: draft.trim() },
          {
            text: draft,
            keepDraft: (draftKey) =>
              open() && drafts.setIfKept(refusedDraftName(draftKey), () => draft),
            onDraftReplaced: () => drafts.set(draftName(key), ""),
          }
        );
      } finally {
        mint.mockRestore();
      }
    }
  }
}

interface Flight {
  readonly request: WriteRequest;
  readonly bounds: WriteBounds;
  readonly answer: ReturnType<typeof Promise.withResolvers<unknown>>;
}

interface TextInCustody {
  readonly body: string;
  readonly draft: string;
  readonly key: string;
  saved: boolean;
  settled: boolean;
  stopped: boolean;
  landed: boolean;
  discarded: boolean;
  closeAndSavedCopyRefused: boolean;
  sentAt: number | undefined;
}

const faultKinds = ["once", "pair", "entry"] as const;
type FaultKind = (typeof faultKinds)[number];

interface Fault {
  readonly kind: FaultKind;
  readonly at: number;
}

interface WriteFault {
  readonly action: string;
  readonly at: number;
  readonly call: "removeItem" | "setItem";
  readonly name: string;
  readonly ofAction: number;
}

async function exercise(
  surface: Surface,
  seed: number,
  actions: readonly Action[],
  focus?: "partial" | "stop",
  fault?: Fault,
  refuseCloses = false
) {
  const coverage = { firstSaveFailed: false, movedClockBack: false, savedSeveralTexts: false };
  let knownLimitCases = 0;
  let written = 0;
  const refusals: WriteFault[] = [];
  await onFakeClock(async () => {
    const started = Date.now();
    const texts: TextInCustody[] = [];
    function anotherText(): TextInCustody {
      const index = texts.length;
      const words = `Deliberate ${surface} text ${index + 1} for seed ${seed}`;
      const draft = surface === "search" ? `  ${words}  ` : words;
      const text = {
        body: surface === "search" ? `CORE-1: ${words}` : words,
        draft,
        key: keyMinted(started + index),
        saved: false,
        settled: false,
        stopped: false,
        landed: false,
        discarded: false,
        closeAndSavedCopyRefused: false,
        sentAt: undefined,
      };
      texts.push(text);
      return text;
    }
    let active = anotherText();
    const trace: string[] = [];
    let current = "setup";
    let actionWrites = 0;
    let live: Storage | undefined;
    let refusedName: string | undefined;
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
    function countWrites(storage: Storage) {
      live = storage;
      const { removeItem, setItem } = storage;
      const write = (call: WriteFault["call"], name: string) => {
        if (storage !== live) return;
        written += 1;
        actionWrites += 1;
        if (
          fault === undefined ||
          !(
            written === fault.at ||
            (fault.kind === "pair" && written === fault.at + 1) ||
            (fault.kind === "entry" && written > fault.at && name === refusedName)
          )
        )
          return;
        if (written === fault.at && fault.kind === "entry") refusedName = name;
        refusals.push({ action: current, at: written, call, name, ofAction: actionWrites });
        trace.push(
          `write ${written} fails (${fault.kind}: ${call} ${name}, write ${actionWrites} of ${current})`
        );
        throw new DOMException(
          `Failed ${call}`,
          call === "setItem" ? "QuotaExceededError" : "UnknownError"
        );
      };
      storage.setItem = (name, value) => {
        write("setItem", name);
        setItem(name, value);
      };
      storage.removeItem = (name) => {
        write("removeItem", name);
        removeItem(name);
      };
    }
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
    function makeTab(previous?: KeptTab) {
      const tab = keptTab(previous?.ledger);
      tabs.push(tab);
      if (previous !== undefined) copyStorage(previous.storage, tab.storage);
      const setItem = tab.storage.setItem;
      tab.storage.setItem = (name, value) => {
        saves += 1;
        if (fail > 0) {
          if (saves === 1) coverage.firstSaveFailed = true;
          fail -= 1;
          throw new DOMException("Storage is full", "QuotaExceededError");
        }
        setItem(name, value);
        const record = JSON.parse(value) ?? {};
        for (const text of texts) {
          if (
            record.text === text.draft ||
            record.request?.body?.body === text.body ||
            record.label === `“${text.draft}” to the agent on CORE-1` ||
            record.detail?.input?.body === text.body ||
            record.detail?.draft?.draft?.body === text.body
          ) {
            text.saved = true;
          }
        }
      };
      countWrites(tab.storage);
      const drafts = createDraftStore("unsent", tab.storage);
      drafts.signedIn(login);
      return { tab, drafts, writes: new Writes(signedIn(), tab.page(), memoryFiles()) };
    }
    let page = makeTab();
    page.tab.ledger.refuseCloses = refuseCloses;

    async function completeProbePosts() {
      while (probeAnswers.length > 0) {
        for (const accept of probeAnswers.splice(0)) accept();
        await settle();
      }
    }

    async function check(replay?: "once" | "manual") {
      const owed = texts.filter((text) => text.saved && !text.settled);
      if (owed.length === 0 && !texts.some((text) => text.settled)) return;
      const snapshot = keptTab(page.tab.ledger.copy());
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
            drafts.read(draftName(text.key)) === text.draft ||
              drafts.read(refusedDraftName(text.key)) === text.draft ||
              recovered.has(text.draft) ||
              recovered.has(text.body),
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
        for (const text of texts.filter((text) => text.settled)) {
          const sent = automatic.filter((post) => post.body === text.body || post.key === text.key);
          const sinceSend =
            text.sentAt === undefined ? Number.POSITIVE_INFINITY : performance.now() - text.sentAt;
          if (text.closeAndSavedCopyRefused && sinceSend < SEND_DEADLINE_MS) {
            expect(
              sent.map((post) => ({ body: post.body, key: post.key })),
              `known limit (the close and every write and removal of the saved copy refused, ${sinceSend} ms after its last send): at most one replay of ${text.body}, under its key: ${history}`
            ).toEqual(sent.length === 0 ? [] : [{ body: text.body, key: text.key }]);
          } else {
            expect(
              sent,
              `no automatic POST for settled ${text.body}, ${sinceSend} ms after its last send: ${history}`
            ).toEqual([]);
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
        current = action;
        actionWrites = 0;
        const refusedBefore = refusals.length;
        const { key, body, draft } = active;
        const row = page.writes.rows().find((write) => write.key === key);
        const flight = flights.get(key);
        const out = row !== undefined && row.status !== "refused" && row.status !== "made";
        switch (action) {
          case "save draft":
            if (surface === "search" && open && !out && !active.settled && !signedOut) {
              page.drafts.set(draftName(key), draft);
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
            active.sentAt = performance.now();
            if (surface === "search" && action === "same-key retry" && row !== undefined) {
              page.writes.retry(row.id);
            } else {
              void start(page.writes, surface, key, draft, page.drafts, () => open, row?.id).catch(
                () => {}
              );
            }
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
                label: `“${draft}” to the agent on CORE-1`,
                request: null,
              });
            }
            const previous = page;
            page = makeTab(previous.tab);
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
            if (row?.status === "refused" && page.writes.discard(row.id)) {
              active.settled = true;
              active.discarded = true;
            }
            break;
          case "sign out":
            page.writes.signedOut(login);
            page.drafts.signedOut(login);
            for (const text of texts) {
              text.settled = true;
              text.closeAndSavedCopyRefused = false;
            }
            signedOut = true;
            break;
          case "accept":
            if (!out || flight === undefined) break;
            flight.answer.resolve(null);
            active.settled = true;
            active.landed = true;
            flights.delete(key);
            break;
        }
        await settle();
        const savedName = `dispatch.write:${key}`;
        if (
          refuseCloses &&
          action === "accept" &&
          active.landed &&
          !active.closeAndSavedCopyRefused &&
          fail === Number.POSITIVE_INFINITY &&
          refusals
            .slice(refusedBefore)
            .some((refusal) => refusal.call === "removeItem" && refusal.name === savedName) &&
          page.tab.storage.getItem(savedName) !== null
        ) {
          active.closeAndSavedCopyRefused = true;
          knownLimitCases += 1;
          trace.push(`known limit: the close and every write and removal of ${savedName} refused`);
        }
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
      live = undefined;
      network.mockRestore();
      for (const tab of tabs) tab.close();
    }
  });
  return { ...coverage, knownLimitCases, refusals, written };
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

test.each([
  { name: "compact Search draft", full: false },
  { name: "full Search request from a dashboard without replay permits", full: true },
])("a saved $name is recoverable without posting", async ({ full }) => {
  const text = "  Keep this exact Search text  ";
  const pressedAt = Date.now();
  const key = keyMinted(pressedAt);
  const tab = keptTab();
  const request = full
    ? {
        method: "POST",
        path: "/api/v1/agents/planner/messages",
        body: { body: "CORE-1: Keep this exact Search text", delivery: "aside" },
      }
    : null;
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: full ? "POST" : null,
      detail: null,
      issue: "CORE-1",
      key,
      keyed: true,
      kind: "write",
      label: `“${text}” to the agent on CORE-1`,
      login,
      presentation: "indicator",
      pressedAt,
      ...(full ? { replaySince: performance.timeOrigin + performance.now() } : {}),
      request,
      sent: full,
      state: { status: "sending" },
      target: null,
      version: 1,
    })
  );
  const writes = new Writes(signedIn(), tab.page(), memoryFiles());
  const post = spyOn(api, "send").mockResolvedValue(null as never);
  try {
    expect(tab.kept(key)).toMatchObject({ request });
    writes.resume(login);
    await settle();
    expect(post).not.toHaveBeenCalled();
    if (full) {
      const [row] = writes.rows();
      expect(row).toMatchObject({
        key,
        label: `“${text}” to the agent on CORE-1`,
        status: "refused",
      });
      expect(writes.requestOf(row?.id ?? 0)).toMatchObject(request ?? {});
    } else {
      expect(writes.rows().map(writeDraft)).toEqual([text]);
    }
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
  "save draft",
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

function faultFor(seed: number, written: number): Fault | undefined {
  let state = Math.imul(seed ^ 0x9e3779b9, 0x85ebca6b) >>> 0;
  state = Math.imul(state ^ (state >>> 13), 0xc2b2ae35) >>> 0;
  state = (state ^ (state >>> 16)) >>> 0;
  const kind = faultKinds[state >>> 29];
  return written > 0 && kind !== undefined ? { kind, at: 1 + (state % written) } : undefined;
}

test("body custody across seeded write, reload, and storage-fault sequences", async () => {
  const surfaces: readonly Surface[] = ["search", "broadcast", "issue comment"];
  const seeds = Number(process.env.DISPATCH_CUSTODY_SEEDS ?? 512);
  expect(Number.isSafeInteger(seeds) && seeds >= 512).toBe(true);
  const counts = { firstSaveFailed: 0, movedClockBack: 0, savedSeveralTexts: 0 };
  const tally = () => ({ injected: 0, afterFirstWriteOfAction: 0, onRemoval: 0, inDraftStore: 0 });
  const faults = { once: tally(), pair: tally(), entry: tally() };
  let pairSecondRefusals = 0;
  let entryRepeatedRefusals = 0;
  let entryRefusedAccepts = 0;
  let entryRefusedSignOuts = 0;
  let closesRefusedWriteFaults = 0;
  let closeAndSavedCopyRefused = 0;
  const positions = new Set<number>();
  for (let seed = 1; seed <= seeds; seed += 1) {
    const surface = surfaces[seed % surfaces.length];
    if (surface === undefined) throw new Error("No surface at the sampled index");
    const actions = sequence(seed);
    const coverage = await exercise(surface, seed, actions);
    if (coverage.firstSaveFailed) counts.firstSaveFailed += 1;
    if (coverage.movedClockBack) counts.movedClockBack += 1;
    if (coverage.savedSeveralTexts) counts.savedSeveralTexts += 1;
    const fault = faultFor(seed, coverage.written);
    if (fault === undefined) continue;
    const { refusals } = await exercise(surface, seed, actions, undefined, fault);
    const [first] = refusals;
    expect(first?.at, `${fault.kind} fault at write ${fault.at} in seed ${seed}`).toBe(fault.at);
    if (first === undefined) continue;
    const kind = faults[fault.kind];
    kind.injected += 1;
    if (first.ofAction > 1) kind.afterFirstWriteOfAction += 1;
    if (first.call === "removeItem") kind.onRemoval += 1;
    if (first.name.startsWith("dispatch.draft:")) kind.inDraftStore += 1;
    if (fault.kind === "pair" && refusals.length > 1) pairSecondRefusals += 1;
    if (fault.kind === "entry") entryRepeatedRefusals += refusals.length - 1;
    if (fault.kind === "entry" && surface !== "search") {
      const refusedIn = new Set(
        refusals
          .filter((refusal) => refusal.name.startsWith("dispatch.write:"))
          .map(({ action }) => action)
      );
      if (refusedIn.has("accept")) entryRefusedAccepts += 1;
      if (refusedIn.has("sign out")) entryRefusedSignOuts += 1;
    }
    if (fault.kind !== "entry") {
      const closed = await exercise(surface, seed, actions, undefined, fault, true);
      if (closed.refusals.some((refusal) => refusal.name.startsWith("dispatch.write:"))) {
        closesRefusedWriteFaults += 1;
      }
      closeAndSavedCopyRefused += closed.knownLimitCases;
    }
    positions.add(first.at);
  }
  expect(counts.firstSaveFailed).toBeGreaterThan(0);
  expect(counts.movedClockBack).toBeGreaterThan(0);
  expect(counts.savedSeveralTexts).toBeGreaterThan(0);
  for (const kind of faultKinds) {
    expect(faults[kind].injected, `${kind} faults injected`).toBeGreaterThan(0);
    expect(faults[kind].afterFirstWriteOfAction, `${kind} faults in an action`).toBeGreaterThan(0);
    expect(faults[kind].onRemoval, `${kind} faults on a removal`).toBeGreaterThan(0);
  }
  expect(pairSecondRefusals).toBeGreaterThan(0);
  expect(entryRepeatedRefusals).toBeGreaterThan(0);
  expect(entryRefusedAccepts, "entry faults that refuse an accept off Search").toBeGreaterThan(0);
  expect(entryRefusedSignOuts, "entry faults that refuse a sign-out off Search").toBeGreaterThan(0);
  expect(
    closesRefusedWriteFaults,
    "saved-request faults while the replay ledger refuses every close"
  ).toBeGreaterThan(0);
  expect(positions.size).toBeGreaterThan(1);
  if (process.env.DISPATCH_CUSTODY_SEEDS !== undefined) {
    console.info({
      seeds,
      ...counts,
      faults,
      pairSecondRefusals,
      entryRepeatedRefusals,
      entryRefusedAccepts,
      entryRefusedSignOuts,
      closesRefusedWriteFaults,
      closeAndSavedCopyRefused,
      writeFaultPositions: positions.size,
    });
  }
}, 900_000);

type RetryCheckpoint = (typeof retryCheckpoints)[number] | "waiting" | "waiting Retry";
type RetryOperation = (typeof retryOperations)[number];

async function inSearchTab(run: (tab: KeptTab, post: Mock<typeof api.send>) => Promise<void>) {
  const tab = keptTab();
  const post = spyOn(api, "send").mockResolvedValue(null as never);
  try {
    await run(tab, post);
  } finally {
    post.mockRestore();
    tab.close();
  }
}

function writesInTab(tab: KeptTab) {
  return new Writes(signedIn(), tab.page(), memoryFiles());
}

interface UnsentRow {
  readonly key: string;
  readonly label: string;
  readonly body: string | undefined;
}

function actionable(writes: Writes): UnsentRow[] {
  return writes
    .rows()
    .filter((row) => row.status === "refused")
    .map((row) => ({
      key: row.key,
      label: row.label,
      body: wordsOf(writes.requestOf(row.id)?.body),
    }));
}

type RetryPost = { readonly key: string; readonly path: string; readonly body: unknown };

async function checkReload(
  tab: KeptTab,
  writes: Writes,
  post: Mock<typeof api.send>,
  trace: string,
  { unrecorded, sameKey = true }: { unrecorded?: RetryPost; sameKey?: boolean } = {}
) {
  const posts = () => capturedPosts(post.mock.calls);
  const before = posts().length;
  const visible = actionable(writes);
  const snapshot = keptTab(tab.ledger.copy());
  try {
    copyStorage(tab.storage, snapshot.storage);
    const reloaded = writesInTab(snapshot);
    reloaded.resume(login);
    await settle();
    const automatic = posts().slice(before);
    if (unrecorded === undefined || automatic.length === 0) {
      expect(automatic, `no automatic POST after ${trace}`).toEqual([]);
    } else {
      expect(automatic, `one exact replay of the unrecorded refusal after ${trace}`).toEqual([
        unrecorded,
      ]);
    }
    expect(
      visible.length,
      `at most one actionable row before reload after ${trace}`
    ).toBeLessThanOrEqual(1);
    const reloadedRows = actionable(reloaded);
    expect(
      sameKey ? reloadedRows : reloadedRows.map(({ key: _key, ...row }) => row),
      `reload visibility after ${trace}`
    ).toEqual(sameKey ? visible : visible.map(({ key: _key, ...row }) => row));
  } finally {
    snapshot.close();
  }
}

async function openWaitingSearch(tab: KeptTab, retry: boolean) {
  const writes = retry ? (await openRetryCheckpoint(tab, "refused")).writes : writesInTab(tab);
  writes.holdFor(login);
  if (retry) writes.retry(writes.rows()[0]?.id ?? 0);
  else {
    void sendToAgent(writes, {
      block: undefined,
      issue: "CORE-1",
      session: "planner",
      words: "Exact deliberate Search text",
    }).catch(() => {});
  }
  await settle();
  const [row] = writes.rows();
  expect(row).toMatchObject({ sent: false, status: "queued" });
  const key = row?.key ?? "";
  expect(tab.kept(key)).toMatchObject(retry ? { request: { method: "POST" } } : { request: null });
  expect(tab.storage.getItem(`dispatch.write-replay:${key}`)).toBeNull();
  return { writes, source: `dispatch.write:${key}`, stage: `dispatch.write-retry:${key}` };
}

test.each([
  ["waiting", false],
  ["waiting", true],
  ["waiting Retry", true],
] as const)("Discard stops a %s when cancellation fails=%p", async (checkpoint, blocked) => {
  return inSearchTab(async (tab, post) => {
    const { writes, source } = await openRetryCheckpoint(tab, checkpoint);
    expect(post).not.toHaveBeenCalled();
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => call !== "getItem" && blocked && name === source
    );
    let discarded: boolean;
    try {
      discarded = writes.discard(writes.rows()[0]?.id ?? 0);
      writes.release(login);
      await settle();
    } finally {
      storage.restore();
    }
    expect(post).not.toHaveBeenCalled();
    expect(discarded).toBe(!blocked);
    await checkReload(tab, writes, post, "Discard before send");
  });
});

test.each([
  ["sign-out here", "staged"],
  ["sign-out elsewhere", "staged"],
  ["sign-out here", "active and staged"],
  ["sign-out elsewhere", "active and staged"],
] as const)(
  "%s cancels the %s Search Retry when storage refuses deletion",
  async (operation, checkpoint) => {
    return inSearchTab(async (tab, post) => {
      const { writes, stage } = await openRetryCheckpoint(tab, checkpoint);
      const name =
        checkpoint === "active and staged" ? `dispatch.write:${writes.rows()[0]?.key}` : stage;
      expect(tab.storage.getItem(name)).not.toBeNull();
      const storage = traceStorage(
        tab.storage,
        undefined,
        (call, item) => call === "removeItem" && item === name
      );
      try {
        if (operation === "sign-out here") writes.signedOut(login);
        else writes.dropLogin(login);
        await settle();
      } finally {
        storage.restore();
      }
      await checkReload(tab, writes, post, operation);
      expect(post).not.toHaveBeenCalled();
    });
  }
);

test.each(["staged", "refused"] as const)(
  "sign-out in another tab retries one failed read of a %s Search row held only in storage",
  async (checkpoint) => {
    return inSearchTab(async (tab, post) => {
      const { source, stage } = await openRetryCheckpoint(tab, checkpoint);
      const name = checkpoint === "staged" ? stage : source;
      expect(tab.storage.getItem(name)).not.toBeNull();
      const elsewhere = writesInTab(tab);
      let failed = false;
      const storage = traceStorage(tab.storage, undefined, (call, item) => {
        if (call !== "getItem" || item !== name || failed) return false;
        failed = true;
        return true;
      });
      try {
        elsewhere.dropLogin(login);
        await settle();
      } finally {
        storage.restore();
      }
      expect(failed).toBe(true);
      await checkReload(
        tab,
        elsewhere,
        post,
        `sign-out in another tab after one failed ${checkpoint} read`
      );
      expect(post).not.toHaveBeenCalled();
    });
  }
);

function holdNextSend(post: Mock<typeof api.send>) {
  post.mockImplementationOnce((request, bounds) => {
    bounds.sent?.(request);
    return new Promise<never>(() => {});
  });
}

async function openInFlightSearch(tab: KeptTab, post: Mock<typeof api.send>) {
  holdNextSend(post);
  const writes = writesInTab(tab);
  void sendToAgent(writes, {
    block: undefined,
    issue: "CORE-1",
    session: "planner",
    words: "Exact deliberate Search text",
  }).catch(() => {});
  await settle();
  const [sent] = capturedPosts(post.mock.calls);
  expect(sent).toBeDefined();
  const key = sent?.key ?? "";
  expect(tab.kept(key)).toMatchObject({ request: { method: "POST" }, sent: true });
  expect(tab.storage.getItem(`dispatch.write-replay:${key}`)).not.toBeNull();
  return { writes, sent: sent as RetryPost };
}

test("a reload replays an in-flight Search Send once under its key", async () => {
  return inSearchTab(async (tab, post) => {
    const { writes, sent } = await openInFlightSearch(tab, post);
    await checkReload(tab, writes, post, "reload of an in-flight Search Send", {
      unrecorded: sent,
    });
    expect(capturedPosts(post.mock.calls)).toEqual([sent, sent]);
  });
});

const signOuts = ["sign-out here", "sign-out elsewhere", "sign-out in another tab"] as const;
const unloadedSignOuts = ["sign-out here", "sign-out in another tab"] as const;

async function signOutInFlight(
  operation: (typeof signOuts)[number],
  {
    duplicate = false,
    failAt,
    reloadAfterMs,
    run = 1,
    refuseCancelWrites = false,
    refuseEntryReads = false,
    refuseFence = false,
    refuseEntryWrites = false,
    refuseListing = false,
    refuseRemoval = false,
    refuseReplayReads = false,
    refuseReplayRemoval = false,
    refuseReplayWrites = false,
    refuseStagedReads = false,
    refuseWrites = false,
    unloaded = false,
  }: {
    duplicate?: boolean;
    failAt?: number | ReadonlySet<number>;
    reloadAfterMs?: number;
    run?: number;
    refuseCancelWrites?: boolean;
    refuseEntryReads?: boolean;
    refuseFence?: boolean;
    refuseEntryWrites?: boolean;
    refuseListing?: boolean;
    refuseRemoval?: boolean;
    refuseReplayReads?: boolean;
    refuseReplayRemoval?: boolean;
    refuseReplayWrites?: boolean;
    refuseStagedReads?: boolean;
    refuseWrites?: boolean;
    unloaded?: boolean;
  } = {}
): Promise<SignedOutInFlight> {
  const tab = keptTab();
  const post = spyOn(api, "send").mockResolvedValue(null as never);
  try {
    const { writes, sent } = await openInFlightSearch(tab, post);
    const permit = Reflect.get(tab.kept(sent.key) as object, "replayPermit");
    expect(typeof permit).toBe("number");
    const signingOut =
      unloaded || operation === "sign-out in another tab" ? writesInTab(tab) : writes;
    const refusals = [
      [refuseListing, "key", ""],
      [refuseStagedReads, "getItem", "dispatch.write-retry:"],
      [refuseReplayReads, "getItem", "dispatch.write-replay:"],
      [refuseReplayRemoval, "removeItem", "dispatch.write-replay:"],
      [refuseReplayWrites, "setItem", "dispatch.write-replay:"],
      [refuseEntryReads, "getItem", "dispatch.write:"],
      [refuseEntryWrites, "setItem", "dispatch.write:"],
      [refuseRemoval, "removeItem", "dispatch.write"],
      [refuseWrites, "setItem", "dispatch.write"],
    ] as const;
    const storage = traceStorage(
      tab.storage,
      failAt,
      (call, name, value) =>
        (refuseCancelWrites &&
          call === "setItem" &&
          `${name}`.startsWith("dispatch.write:") &&
          value === "null") ||
        refusals.some(
          ([refused, refusedCall, prefix]) =>
            refused && call === refusedCall && `${name}`.startsWith(prefix)
        ),
      run
    );
    const sentBefore = post.mock.calls.length;
    tab.ledger.refuseFences = refuseFence;
    let error: unknown;
    try {
      if (operation === "sign-out here") signingOut.signedOut(login);
      else signingOut.dropLogin(login);
      await settle();
    } catch (caught) {
      error = caught;
    } finally {
      storage.restore();
    }
    const during = capturedPosts(post.mock.calls.slice(sentBefore));
    const permission = tab.storage.getItem(`dispatch.write-replay:${sent.key}`);
    const savedRequest = Reflect.get((tab.kept(sent.key) ?? {}) as object, "request") != null;
    const savedPermit: unknown = Reflect.get((tab.kept(sent.key) ?? {}) as object, "replayPermit");
    const other = await reloadAs(tab, "bob", post);
    const later =
      reloadAfterMs === undefined
        ? undefined
        : spyOn(performance, "now").mockReturnValue(
            Number(permit) - performance.timeOrigin + reloadAfterMs
          );
    let same: ReloadedAndRetried;
    let copy: Reloaded | undefined;
    try {
      if (duplicate) {
        holdNextSend(post);
        copy = await reloadAs(tab, login, post);
      }
      holdNextSend(post);
      same = await reloadAs(tab, login, post, true, true);
    } finally {
      later?.mockRestore();
    }
    return {
      sent,
      calls: storage.calls.length,
      refused: storage.refused,
      faulted: storage.faulted,
      faultedAt: storage.faultedAt,
      listingGaveUp: listingFailedTwice(storage),
      during,
      permission,
      savedRequest,
      savedPermit,
      automatic: same.posts,
      again: same.again,
      rows: same.rows,
      unsent: same.unsent,
      retried: same.retried,
      other,
      duplicate: copy,
      error,
    };
  } finally {
    post.mockRestore();
    tab.close();
  }
}

interface Reloaded {
  readonly posts: RetryPost[];
  readonly rows: string[];
}

interface ReloadedTwice extends Reloaded {
  readonly again: RetryPost[];
}

interface ReloadedAndRetried extends ReloadedTwice {
  readonly unsent: UnsentRow[];
  readonly retried: RetryPost[];
}

type Reloadable = Pick<KeptTab, "ledger" | "storage">;

async function reloadAs(
  from: Reloadable,
  person: string,
  post: Mock<typeof api.send>
): Promise<Reloaded>;
async function reloadAs(
  from: Reloadable,
  person: string,
  post: Mock<typeof api.send>,
  twice: true
): Promise<ReloadedTwice>;
async function reloadAs(
  from: Reloadable,
  person: string,
  post: Mock<typeof api.send>,
  twice: true,
  retry: true
): Promise<ReloadedAndRetried>;
async function reloadAs(
  from: Reloadable,
  person: string,
  post: Mock<typeof api.send>,
  twice = false,
  retry = false
): Promise<Reloaded | ReloadedTwice | ReloadedAndRetried> {
  const reloaded = keptTab(from.ledger);
  try {
    copyStorage(from.storage, reloaded.storage);
    const before = post.mock.calls.length;
    const writes = new Writes(signedIn(person), reloaded.page(), memoryFiles());
    writes.resume(person);
    await settle();
    const first = {
      posts: capturedPosts(post.mock.calls.slice(before)),
      rows: writes.rows().map((row) => row.status),
    };
    if (!twice) return first;
    const again = (await reloadAs(reloaded, person, post)).posts;
    if (!retry) return { ...first, again };
    const unsent = actionable(writes);
    const beforeRetry = post.mock.calls.length;
    for (const row of writes.rows()) if (row.status === "refused") writes.retry(row.id);
    await settle();
    return { ...first, again, unsent, retried: capturedPosts(post.mock.calls.slice(beforeRetry)) };
  } finally {
    reloaded.close();
  }
}

interface SignedOutInFlight {
  readonly sent: RetryPost;
  readonly calls: number;
  readonly refused: readonly StorageCall[];
  readonly faulted: readonly StorageCall[];
  readonly faultedAt: readonly number[];
  readonly listingGaveUp: boolean;
  readonly during: RetryPost[];
  readonly permission: string | null;
  readonly savedRequest: boolean;
  readonly savedPermit: unknown;
  readonly automatic: RetryPost[];
  readonly again: RetryPost[];
  readonly rows: string[];
  readonly unsent: UnsentRow[];
  readonly retried: RetryPost[];
  readonly other: Reloaded;
  readonly duplicate: Reloaded | undefined;
  readonly error: unknown;
}

function expectSignedOutSafely(result: SignedOutInFlight, trace: string) {
  expect(result.during, `no POST during ${trace}`).toEqual([]);
  expect(result.other, `nothing shown or sent to another person after ${trace}`).toEqual({
    posts: [],
    rows: [],
  });
  expect(result.error, `${trace} completes`).toBeUndefined();
  expect(result.again, `no POST on a second reload after ${trace}`).toEqual([]);
}

function expectSignedOut(result: SignedOutInFlight, trace: string, unsentRow = false) {
  expectSignedOutSafely(result, trace);
  expect(result.automatic, `no automatic POST after ${trace}`).toEqual([]);
  expect(
    unsentRow ? [[], ["refused"]] : [[]],
    `${unsentRow ? "at most one unsent row" : "no row"} after reload after ${trace}`
  ).toContainEqual(result.rows);
}

function expectAtMostOneReplay(result: SignedOutInFlight, trace: string) {
  expectSignedOutSafely(result, trace);
  expect([[], [result.sent]], `at most one exact replay after ${trace}`).toContainEqual(
    result.automatic
  );
  if (result.automatic.length === 0) {
    expect([[], ["refused"]], `at most one unsent row after ${trace}`).toContainEqual(result.rows);
  }
}

const searchText = "Exact deliberate Search text";
const keptSearch = {
  body: `CORE-1: ${searchText}`,
  label: `“${searchText}” to the agent on CORE-1`,
} as const;

function expectKeptForRetry(result: SignedOutInFlight, trace: string) {
  expectSignedOut(result, trace, true);
  expect(result.rows, `one unsent row after ${trace}`).toEqual(["refused"]);
  expect(result.unsent, `the exact text kept in the unsent row after ${trace}`).toEqual([
    { ...keptSearch, key: result.sent.key },
  ]);
  expect(wordsOf(result.sent.body)).toBe(keptSearch.body);
  expect(result.retried, `Retry sends it once under its key after ${trace}`).toEqual([result.sent]);
}

test.each([...signOuts])(
  "%s stops an in-flight Search Send from replaying while storage refuses every removal",
  async (operation) => {
    expectSignedOut(await signOutInFlight(operation, { refuseRemoval: true }), operation);
  }
);

test.each([...signOuts])(
  "%s stops an in-flight Search Send through one or two storage faults in a row at any call",
  async (operation) => {
    const base = await signOutInFlight(operation);
    expectSignedOut(base, operation);
    expect(base.calls).toBeGreaterThan(0);
    for (let failAt = 1; failAt <= base.calls; failAt += 1) {
      const one = await signOutInFlight(operation, { failAt });
      expect(one.calls).toBeGreaterThanOrEqual(failAt);
      expectSignedOut(one, `${operation}, storage call ${failAt}`);
      const two = await signOutInFlight(operation, { failAt, run: 2 });
      expect(two.calls).toBeGreaterThanOrEqual(failAt + 1);
      expectSignedOut(
        two,
        `${operation}, storage calls ${failAt} and ${failAt + 1}`,
        operation === "sign-out in another tab"
      );
    }
  }
);

const listingCalls: readonly StorageCall[] = ["length", "key"];

function listingFailedTwice({
  calls,
  faultedAt,
}: {
  readonly calls: readonly StorageCall[];
  readonly faultedAt: readonly number[];
}): boolean {
  return faultedAt.some(
    (position) =>
      calls[position - 1] === "length" &&
      faultedAt.includes(position - 1) &&
      listingCalls.includes(calls[position - 2] ?? "getItem")
  );
}

const longFaultRuns = [
  ["sign-out here", "has loaded", false, [3, 4, 5, 6], undefined],
  ["sign-out here", "has not loaded", true, [1, 2, 3, 4, 5, 6], 4],
  ["sign-out elsewhere", "has loaded", false, [3, 4, 5, 6], undefined],
  ["sign-out in another tab", "has not loaded", true, [3, 4, 5, 6], 5],
] as const;

test.each(longFaultRuns)(
  "%s by a page that %s an in-flight Search Send sends nothing through three storage faults in a row, and when both tries of a listing fail and its replay permission survives, sends nothing on its own and keeps the exact text in one unsent row whose Retry sends it once",
  async (operation, _loaded, unloaded, runs, fewestSurviving) => {
    const base = await signOutInFlight(operation, { unloaded });
    expectSignedOut(base, operation);
    expect(base.calls).toBeGreaterThan(0);
    const survivedAfter = new Set<number>();
    for (const run of runs) {
      for (let failAt = 1; failAt <= base.calls; failAt += 1) {
        const trace = `${operation}, ${run} storage faults in a row from call ${failAt}`;
        const result = await signOutInFlight(operation, { failAt, run, unloaded });
        expect(result.faulted.length, `${trace} faults a call`).toBeGreaterThan(0);
        if (run <= 3 || !result.listingGaveUp) {
          expectSignedOut(result, trace, true);
          continue;
        }
        const permission = JSON.parse(result.permission ?? "null");
        if (permission?.login !== login || !result.savedRequest) {
          expectSignedOut(result, trace, true);
          continue;
        }
        survivedAfter.add(run);
        expectKeptForRetry(
          result,
          `${trace}, with the permission and the saved request left in storage`
        );
        const late = await signOutInFlight(operation, {
          failAt,
          run,
          unloaded,
          reloadAfterMs: 30_000,
        });
        expectKeptForRetry(late, `${trace}, reload at 30,000 ms`);
      }
    }
    expect(
      survivedAfter.size === 0 ? undefined : Math.min(...survivedAfter),
      `fewest faults in a row that leave the replay permission and the saved request after ${operation}`
    ).toBe(fewestSurviving);
  }
);

const removalRefusedRuns = [
  ["sign-out here", "has loaded", false],
  ["sign-out here", "has not loaded", true],
  ["sign-out elsewhere", "has loaded", false],
  ["sign-out in another tab", "has not loaded", true],
] as const;

test.each(removalRefusedRuns)(
  "%s by a page that %s an in-flight Search Send sends nothing through three storage faults in a row while storage refuses every removal",
  async (operation, _loaded, unloaded) => {
    const base = await signOutInFlight(operation, { refuseRemoval: true, unloaded });
    expectSignedOut(base, operation);
    expect(base.refused).toContain("removeItem");
    for (const run of [1, 2, 3]) {
      for (let failAt = 1; failAt <= base.calls; failAt += 1) {
        const trace = `${operation} with every removal refused, ${run} storage faults in a row from call ${failAt}`;
        const result = await signOutInFlight(operation, {
          failAt,
          refuseRemoval: true,
          run,
          unloaded,
        });
        expect(result.faulted.length, `${trace} faults a call`).toBeGreaterThan(0);
        expectSignedOut(result, trace, true);
      }
    }
  }
);

const replayingSchedules = [
  ["sign-out here", "7, 8", true, false, 1],
  ["sign-out here", "7, 8, 12, 13", false, false, 0],
  ["sign-out here", "1, 8, 9, 13, 14", false, false, 0],
  ["sign-out here", "4, 8, 9, 13, 14", false, false, 0],
  ["sign-out here", "7, 8, 9, 10, 14", false, false, 1],
  ["sign-out here", "7, 8, 12, 13, 14", false, false, 0],
  ["sign-out here", "7, 8, 10, 14", false, false, 1],
  ["sign-out here", "2, 9, 10, 14, 15", false, false, 0],
  ["sign-out here", "5, 9, 10, 14, 15", false, false, 0],
  ["sign-out here", "7, 8, 12, 13, 15", false, false, 0],
  ["sign-out here", "7, 8, 11, 15", false, false, 0],
  ["sign-out here", "3, 10, 11, 15, 16", false, false, 0],
  ["sign-out here", "6, 10, 11, 15, 16", false, false, 0],
  ["sign-out here", "7, 8, 12, 13, 16", false, false, 0],
  ["sign-out in another tab", "4, 11, 12, 14, 15", false, false, 1],
  ["sign-out in another tab", "14, 15", true, true, 1],
  ["sign-out in another tab", "4, 12, 13, 15", false, false, 1],
  ["sign-out in another tab", "5, 13, 14, 16", false, false, 0],
  ["sign-out here", "7, 8, 13, 14, 15, 16, 17", false, true, 0],
  ["sign-out here", "7, 8, 15, 16, 17, 18, 19", true, false, 1],
] as const;

test.each(replayingSchedules)(
  "%s by a page that has not loaded an in-flight Search Send sends nothing on a reload at 29,999 ms or 30,000 ms after storage faults at calls %s (every removal refused: %p; both tries of a listing fail: %p; unsent rows: %d)",
  async (operation, positions, refuseRemoval, gaveUp, unsentRows) => {
    const schedule = positions.split(", ").map(Number);
    for (const reloadAfterMs of [29_999, 30_000]) {
      const trace = `${operation}, storage faults at calls ${positions}${refuseRemoval ? " with every removal refused" : ""}, reload at ${reloadAfterMs} ms`;
      const result = await signOutInFlight(operation, {
        failAt: new Set(schedule),
        refuseRemoval,
        reloadAfterMs,
        unloaded: true,
      });
      expect(result.faultedAt, `${trace} faults every listed call`).toEqual(schedule);
      expect(result.listingGaveUp, `${trace}: both tries of a listing fail`).toBe(gaveUp);
      expectSignedOut(result, trace, unsentRows === 1);
      expect(result.rows, `${unsentRows} unsent rows after ${trace}`).toEqual(
        Array.from({ length: unsentRows }, () => "refused")
      );
    }
  }
);

const unreadStage = { refuseRemoval: true, refuseStagedReads: true, unloaded: true } as const;

test.each([...unloadedSignOuts])(
  "%s by a page that has not loaded an in-flight Search Send sends nothing and keeps one unsent row when the stage cannot be read and the permission can be neither removed nor overwritten, also after one more storage fault at any call",
  async (operation) => {
    const faults = { ...unreadStage, refuseReplayWrites: true } as const;
    const trace = `${operation} with the stage unread, every removal and every permission write refused`;
    const base = await signOutInFlight(operation, faults);
    expect(base.refused).toEqual(expect.arrayContaining(["getItem", "removeItem", "setItem"]));
    expectSignedOut(base, trace, true);
    expect(base.rows, `one unsent row after ${trace}`).toEqual(["refused"]);
    for (let failAt = 1; failAt <= base.calls; failAt += 1) {
      const result = await signOutInFlight(operation, { ...faults, failAt });
      const faulted = `${trace}, and a storage fault at call ${failAt}`;
      expectSignedOut(result, faulted, true);
      expect(result.rows, `one unsent row after ${faulted}`).toEqual(["refused"]);
    }
  }
);

test.each(removalRefusedRuns)(
  "%s by a page that %s an in-flight Search Send sends nothing and cancels the saved request, so the same person sees no row, when neither the stage nor the saved request can be read and the permission can be neither removed nor overwritten",
  async (operation, _loaded, unloaded) => {
    const trace = `${operation} with the stage and the saved request unread, every removal and every permission write refused`;
    const result = await signOutInFlight(operation, {
      refuseEntryReads: true,
      refuseRemoval: true,
      refuseReplayWrites: true,
      refuseStagedReads: true,
      unloaded,
    });
    expect(result.refused).toEqual(expect.arrayContaining(["getItem", "removeItem", "setItem"]));
    expectSignedOut(result, trace);
  }
);

const disarmRefusals = {
  "storage accepts every removal but refuses every read of the stage and the permission and every write of the permission and the saved request":
    {
      refuseEntryWrites: true,
      refuseReplayReads: true,
      refuseReplayWrites: true,
      refuseStagedReads: true,
    },
  "storage refuses every read of the stage, every removal and every write of the permission": {
    refuseRemoval: true,
    refuseReplayWrites: true,
    refuseStagedReads: true,
  },
  "storage refuses every removal and every write of the permission": {
    refuseRemoval: true,
    refuseReplayWrites: true,
  },
} as const;

test.each(
  removalRefusedRuns.flatMap(([operation, loaded, unloaded]) =>
    Object.keys(disarmRefusals).map(
      (refusals) => [operation, loaded, refusals as keyof typeof disarmRefusals, unloaded] as const
    )
  )
)(
  "%s by a page that %s an in-flight Search Send sends nothing when %s, also after storage faults at any one call or any two consecutive calls, unless that page has not loaded the send and both tries of a listing fail",
  async (operation, _loaded, refusals, unloaded) => {
    const faults = { ...disarmRefusals[refusals], unloaded };
    const trace = `${operation} when ${refusals}`;
    const base = await signOutInFlight(operation, faults);
    expect(base.refused).toContain("setItem");
    expectSignedOut(base, trace, true);
    for (let at = 1; at <= base.calls; at += 1) {
      for (const failAt of [new Set([at]), new Set([at, at + 1])]) {
        const result = await signOutInFlight(operation, { ...faults, failAt });
        const faulted = `${trace}, and storage faults at calls ${[...failAt].join(", ")}`;
        if (unloaded && result.listingGaveUp) expectAtMostOneReplay(result, faulted);
        else expectSignedOut(result, faulted, true);
      }
    }
  }
);

test.each([...unloadedSignOuts])(
  "%s by a page that has not loaded an in-flight Search Send sends nothing and keeps one unsent row when the stage cannot be read and every removal is refused",
  async (operation) => {
    const trace = `${operation} with the stage unread and every removal refused`;
    const result = await signOutInFlight(operation, unreadStage);
    expect(result.refused).toEqual(expect.arrayContaining(["getItem", "removeItem"]));
    expectSignedOut(result, trace, true);
    expect(result.rows, `one unsent row after ${trace}`).toEqual(["refused"]);
  }
);

const unreadable = {
  "the stage and the permission can be read": {},
  "the stage cannot be read": { refuseStagedReads: true },
  "the permission cannot be read": { refuseReplayReads: true },
} as const;

test.each(
  unloadedSignOuts.flatMap((operation) =>
    Object.keys(unreadable).map((reads) => [operation, reads as keyof typeof unreadable] as const)
  )
)(
  "%s by a page that has not loaded an in-flight Search Send sends nothing and leaves its replay permission as JSON null when %s and every removal and every write of the saved request is refused",
  async (operation, reads) => {
    const trace = `${operation} when ${reads}, with every removal and every saved-request write refused`;
    const result = await signOutInFlight(operation, {
      ...unreadable[reads],
      refuseEntryWrites: true,
      refuseRemoval: true,
      unloaded: true,
    });
    expect(result.refused).toContain("removeItem");
    expect(result.permission, `the stored permission after ${trace}`).toBe("null");
    expectSignedOut(result, trace, true);
    expect(result.rows, `one unsent row after ${trace}`).toEqual(["refused"]);
  }
);

test.each([...unloadedSignOuts])(
  "%s by a page that has not loaded an in-flight Search Send, with the stage unread and every write and removal refused, sends nothing on its own and keeps the exact text in one unsent row whose Retry sends it once",
  async (operation) => {
    const faults = { ...unreadStage, refuseWrites: true } as const;
    const trace = `${operation} with the stage unread and every write and removal refused`;
    for (const reloadAfterMs of [29_999, 30_000]) {
      const result = await signOutInFlight(operation, { ...faults, reloadAfterMs });
      expect(result.refused).toEqual(expect.arrayContaining(["getItem", "removeItem", "setItem"]));
      expectKeptForRetry(result, `${trace}, reload at ${reloadAfterMs} ms`);
    }
  }
);

test.each([
  [
    "every removal",
    "the permission is withdrawn from the saved request, so the reloads send nothing and show one unsent row",
    false,
    false,
  ],
  [
    "every write and removal",
    "the permission is never withdrawn, so the first reload with storage working sends it once and the second sends nothing",
    true,
    false,
  ],
  [
    "every write and removal and fails the second and third reads of the permission",
    "the permission is never withdrawn, so the first reload with storage working sends it once and the second sends nothing",
    true,
    true,
  ],
] as const)(
  "an in-flight Search Send across a reload that refuses %s, then two reloads with storage working: %s",
  async (_refusals, _outcome, refuseWrites, failPermissionReads) => {
    return inSearchTab(async (tab, post) => {
      const { sent } = await openInFlightSearch(tab, post);
      const faulted = keptTab(tab.ledger);
      try {
        copyStorage(tab.storage, faulted.storage);
        const before = post.mock.calls.length;
        holdNextSend(post);
        let permissionReads = 0;
        const storage = traceStorage(
          faulted.storage,
          undefined,
          (call, name) =>
            `${name}`.startsWith("dispatch.write") &&
            (call === "removeItem" ||
              (refuseWrites && call === "setItem") ||
              (failPermissionReads &&
                call === "getItem" &&
                `${name}`.startsWith("dispatch.write-replay:") &&
                [2, 3].includes(++permissionReads)))
        );
        try {
          new Writes(signedIn(login), faulted.page(), memoryFiles()).resume(login);
          await settle();
        } finally {
          storage.restore();
        }
        expect(storage.refused).toContain("removeItem");
        expect(capturedPosts(post.mock.calls.slice(before)), "the faulted reload").toEqual([]);
        expect(typeof Reflect.get(faulted.kept(sent.key) as object, "replayPermit")).toBe(
          refuseWrites ? "number" : "undefined"
        );
        expect(await reloadAs(faulted, login, post, true)).toEqual(
          refuseWrites
            ? { posts: [sent], rows: ["sending"], again: [] }
            : { posts: [], rows: ["refused"], again: [] }
        );
      } finally {
        faulted.close();
      }
    });
  }
);

async function signInInFlight(
  refuse: (call: StorageCall, name: unknown) => boolean,
  failAt?: ReadonlySet<number>
) {
  const tab = keptTab();
  const post = spyOn(api, "send").mockResolvedValue(null as never);
  try {
    const { sent } = await openInFlightSearch(tab, post);
    const before = post.mock.calls.length;
    const storage = traceStorage(tab.storage, failAt, refuse);
    let rows: string[];
    try {
      const writes = new Writes(signedIn("bob"), tab.page(), memoryFiles());
      writes.resume("bob");
      await settle();
      rows = writes.rows().map((row) => row.status);
    } finally {
      storage.restore();
    }
    const bob = { posts: capturedPosts(post.mock.calls.slice(before)), rows };
    const isWrite = (call: StorageCall) => call === "setItem" || call === "removeItem";
    const writesTried = storage.calls.filter(isWrite).length;
    const writesFailed = [...storage.refused, ...storage.faulted].filter(isWrite).length;
    holdNextSend(post);
    return {
      sent,
      calls: storage.calls.length,
      refused: storage.refused,
      listingGaveUp: listingFailedTwice(storage),
      everyWriteFailed: writesTried > 0 && writesFailed === writesTried,
      bob,
      alice: await reloadAs(tab, login, post, true),
    };
  } finally {
    post.mockRestore();
    tab.close();
  }
}

type SignInRefusal = "permission writes" | "request writes" | "request reads";

function refusingSignIn(refusals: readonly SignInRefusal[]) {
  return (call: StorageCall, name: unknown) => {
    const permission = `${name}`.startsWith("dispatch.write-replay:");
    const request = `${name}`.startsWith("dispatch.write:");
    return (
      (call === "removeItem" && `${name}`.startsWith("dispatch.write")) ||
      (call === "setItem" &&
        ((permission && refusals.includes("permission writes")) ||
          (request && refusals.includes("request writes")))) ||
      (call === "getItem" && request && refusals.includes("request reads"))
    );
  };
}

test.each([
  ["every removal", [], []],
  ["every removal and every write of the permission", ["permission writes"], []],
  ["every removal and every write of the saved request", ["request writes"], ["refused"]],
  ["every removal and every read of the saved request", ["request reads"], ["refused"]],
  [
    "every removal, every write of the permission and every read of the saved request",
    ["permission writes", "request reads"],
    [],
  ],
] as const)(
  "signing in as someone else while storage refuses %s shows and sends them nothing and leaves the first person no automatic POST, also after storage faults at any one call or any two consecutive calls unless both tries of a listing fail or every write and removal the sign-in tries fails",
  async (refusals, kinds, rows) => {
    const refuse = refusingSignIn(kinds);
    const base = await signInInFlight(refuse);
    expect(base.refused).toContain("removeItem");
    expect(base.bob, `another person's sign-in while storage refuses ${refusals}`).toEqual({
      posts: [],
      rows: [],
    });
    expect(base.alice, `the first person's reloads after that sign-in`).toEqual({
      posts: [],
      rows: [...rows],
      again: [],
    });
    for (let at = 1; at <= base.calls; at += 1) {
      for (const failAt of [new Set([at]), new Set([at, at + 1])]) {
        const result = await signInInFlight(refuse, failAt);
        const trace = `sign-in as someone else while storage refuses ${refusals}, and storage faults at calls ${[...failAt].join(", ")}`;
        expect(result.bob, trace).toEqual({ posts: [], rows: [] });
        expect(result.alice.again, `no second reload POST after ${trace}`).toEqual([]);
        expect(
          result.listingGaveUp || result.everyWriteFailed ? [[], [result.sent]] : [[]],
          `automatic POSTs on the first person's reload after ${trace}`
        ).toContainEqual(result.alice.posts);
        if (result.alice.posts.length === 0) {
          expect([[], ["refused"]], `rows after ${trace}`).toContainEqual(result.alice.rows);
        }
      }
    }
  }
);

test("signing in as someone else while storage refuses every removal and every write of the permission, and fails the first two writes of the saved request, still leaves the first person no POST and no row", async () => {
  let requestWrites = 0;
  const refuse = refusingSignIn(["permission writes"]);
  const result = await signInInFlight(
    (call, name) =>
      refuse(call, name) ||
      (call === "setItem" && `${name}`.startsWith("dispatch.write:") && ++requestWrites <= 2)
  );
  expect(requestWrites).toBeGreaterThan(2);
  expect(result.everyWriteFailed).toBe(false);
  expect(result.bob).toEqual({ posts: [], rows: [] });
  expect(result.alice).toEqual({ posts: [], rows: [], again: [] });
});

test("a reload that can read neither an in-flight Search Send's saved request nor its permission sends nothing and disarms the permission, so two reloads with storage working send nothing and show one unsent row", async () => {
  return inSearchTab(async (tab, post) => {
    await openInFlightSearch(tab, post);
    const before = post.mock.calls.length;
    holdNextSend(post);
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) =>
        call === "getItem" &&
        (`${name}`.startsWith("dispatch.write:") || `${name}`.startsWith("dispatch.write-replay:"))
    );
    try {
      new Writes(signedIn(login), tab.page(), memoryFiles()).resume(login);
      await settle();
    } finally {
      storage.restore();
    }
    expect(storage.refused).toContain("getItem");
    expect(capturedPosts(post.mock.calls.slice(before)), "the reload that cannot read").toEqual([]);
    expect(await reloadAs(tab, login, post, true)).toEqual({
      posts: [],
      rows: ["refused"],
      again: [],
    });
  });
});

test.each([
  ["cannot read the saved request", false],
  ["cannot read the saved request and fails the first read of its permission", true],
] as const)(
  "a reload that %s, while its permission names this login, keeps the permission, so the next reload with storage working sends it once",
  async (_label, failFirstPermissionRead) => {
    return inSearchTab(async (tab, post) => {
      const { sent } = await openInFlightSearch(tab, post);
      const faulted = keptTab(tab.ledger);
      try {
        copyStorage(tab.storage, faulted.storage);
        const before = post.mock.calls.length;
        holdNextSend(post);
        let permissionReads = 0;
        const storage = traceStorage(
          faulted.storage,
          undefined,
          (call, name) =>
            call === "getItem" &&
            (`${name}`.startsWith("dispatch.write:") ||
              (failFirstPermissionRead &&
                `${name}`.startsWith("dispatch.write-replay:") &&
                ++permissionReads === 1))
        );
        try {
          new Writes(signedIn(login), faulted.page(), memoryFiles()).resume(login);
          await settle();
        } finally {
          storage.restore();
        }
        expect(storage.refused).toContain("getItem");
        expect(capturedPosts(post.mock.calls.slice(before)), "the faulted reload").toEqual([]);
        expect(await reloadAs(faulted, login, post, true)).toEqual({
          posts: [sent],
          rows: ["sending"],
          again: [],
        });
      } finally {
        faulted.close();
      }
    });
  }
);

test.each([...signOuts])(
  "%s while storage refuses every write and removal replays an in-flight Search Send at most once",
  async (operation) => {
    const result = await signOutInFlight(operation, { refuseRemoval: true, refuseWrites: true });
    expect(result.refused).toContain("setItem");
    expectAtMostOneReplay(result, `${operation} with every write and removal refused`);
  }
);

test.each([...unloadedSignOuts])(
  "%s by a page that has not loaded an in-flight Search Send keeps it from another person while storage refuses every listing",
  async (operation) => {
    const result = await signOutInFlight(operation, { refuseListing: true, unloaded: true });
    expect(result.refused).toContain("key");
    expectAtMostOneReplay(result, `${operation} with every listing refused`);
  }
);

const writesRefused = { refuseRemoval: true, refuseWrites: true } as const;
const listingRefused = { refuseListing: true, unloaded: true } as const;
const replayLimits = [
  ["sign-out here", "every write and removal refused", writesRefused],
  ["sign-out elsewhere", "every write and removal refused", writesRefused],
  ["sign-out in another tab", "every write and removal refused", writesRefused],
  ["sign-out here", "every listing refused on a page that has not loaded it", listingRefused],
  [
    "sign-out in another tab",
    "every listing refused on a page that has not loaded it",
    listingRefused,
  ],
] as const;

test.each(replayLimits)(
  "%s with %s sends an in-flight Search Send nothing on its own and keeps the exact text in one unsent row whose Retry sends it once",
  async (operation, faultNames, faults) => {
    const refusal = "refuseListing" in faults ? "key" : "setItem";
    for (const reloadAfterMs of [29_999, 30_000]) {
      const result = await signOutInFlight(operation, { ...faults, reloadAfterMs });
      expect(result.refused).toContain(refusal);
      expectKeptForRetry(result, `${operation} with ${faultNames}, reload at ${reloadAfterMs} ms`);
    }
  }
);

test.each(replayLimits)(
  "%s with %s, when the replay ledger also refuses the sign-out, replays an in-flight Search Send at most once across two copies of the tab and only within 30 seconds of its replay permission",
  async (operation, faultNames, faults) => {
    const trace = `${operation} with ${faultNames} and the ledger refusing the sign-out`;
    const early = await signOutInFlight(operation, {
      ...faults,
      duplicate: true,
      refuseFence: true,
      reloadAfterMs: 29_999,
    });
    expectSignedOutSafely(early, `${trace}, reload at 29,999 ms`);
    expect(
      [...(early.duplicate?.posts ?? []), ...early.automatic],
      `one exact replay across both copies at 29,999 ms after ${trace}`
    ).toEqual([early.sent]);
    expect(early.duplicate?.rows, "the copy that replays shows it sending").toEqual(["sending"]);
    expect(early.unsent).toEqual([{ ...keptSearch, key: early.sent.key }]);
    const late = await signOutInFlight(operation, {
      ...faults,
      duplicate: true,
      refuseFence: true,
      reloadAfterMs: 30_000,
    });
    expect(late.duplicate?.posts, `no replay at 30,000 ms after ${trace}`).toEqual([]);
    expectKeptForRetry(late, `${trace}, reload at 30,000 ms`);
  }
);

test.each([
  ["its own login", (permit: number) => ({ login, at: permit }), true],
  ["another person's login", (permit: number) => ({ login: "bob", at: permit }), false],
  ["its own login with another time", (permit: number) => ({ login, at: permit - 1 }), false],
  ["no login, a bare timestamp", (permit: number) => permit, false],
] as const)(
  "a reload replays an in-flight Search Send only under a replay permission that names its login: %s",
  async (_owner, marker, replays) => {
    return inSearchTab(async (tab, post) => {
      const { sent } = await openInFlightSearch(tab, post);
      const permit = Number(Reflect.get(tab.kept(sent.key) as object, "replayPermit"));
      tab.storage.setItem(`dispatch.write-replay:${sent.key}`, JSON.stringify(marker(permit)));
      holdNextSend(post);
      const reloaded = await reloadAs(tab, login, post, true);
      expect(reloaded.posts).toEqual(replays ? [sent] : []);
      if (!replays) expect(reloaded.rows).toEqual(["refused"]);
      expect(reloaded.again).toEqual([]);
    });
  }
);

test("a reload never replays a saved Search Send that holds a replay permission but no recorded send, and keeps it for the reader", async () => {
  return inSearchTab(async (tab, post) => {
    const { sent } = await openInFlightSearch(tab, post);
    const saved = tab.kept(sent.key) as object;
    const permit = Number(Reflect.get(saved, "replayPermit"));
    tab.storage.setItem(`dispatch.write-replay:${sent.key}`, JSON.stringify({ login, at: permit }));
    tab.storage.setItem(`dispatch.write:${sent.key}`, JSON.stringify({ ...saved, sent: false }));
    holdNextSend(post);
    const reloaded = await reloadAs(tab, login, post, true);
    expect(reloaded.posts).toEqual([]);
    expect(reloaded.rows).toEqual(["refused"]);
    expect(reloaded.again).toEqual([]);
  });
});

test("a duplicated tab and its original replay an in-flight Search Send once between them, and the other keeps the exact text for one Retry", async () => {
  return inSearchTab(async (tab, post) => {
    const { sent } = await openInFlightSearch(tab, post);
    const duplicate = keptTab(tab.ledger);
    copyStorage(tab.storage, duplicate.storage);
    try {
      const before = post.mock.calls.length;
      holdNextSend(post);
      holdNextSend(post);
      const pages = [tab, duplicate].map((each) => {
        const writes = new Writes(signedIn(login), each.page(), memoryFiles());
        writes.resume(login);
        return writes;
      });
      await settle();
      expect(
        capturedPosts(post.mock.calls.slice(before)),
        "one replay between both copies"
      ).toEqual([sent]);
      const unsent = pages.flatMap((writes) => actionable(writes));
      expect(unsent, "the copy that did not replay keeps the exact text").toEqual([
        { ...keptSearch, key: sent.key },
      ]);
      const keeper = pages.find((writes) => actionable(writes).length > 0);
      const retryBefore = post.mock.calls.length;
      keeper?.retry(keeper.rows().find((row) => row.status === "refused")?.id ?? 0);
      await settle();
      expect(
        capturedPosts(post.mock.calls.slice(retryBefore)),
        "its Retry sends it once under its key"
      ).toEqual([sent]);
    } finally {
      duplicate.close();
    }
  });
});

test("after a copy of the tab takes the one replay, a Retry's new permission allows one more replay, which a second copy of the tab is then refused", async () => {
  return inSearchTab(async (tab, post) => {
    const { sent } = await openInFlightSearch(tab, post);
    const copies = [keptTab(tab.ledger), keptTab(tab.ledger)];
    const later = [keptTab(tab.ledger), keptTab(tab.ledger)];
    try {
      for (const copy of copies) copyStorage(tab.storage, copy.storage);
      const before = post.mock.calls.length;
      holdNextSend(post);
      holdNextSend(post);
      const reloaded = copies.map((copy) => {
        const writes = new Writes(signedIn(login), copy.page(), memoryFiles());
        writes.resume(login);
        return writes;
      });
      await settle();
      expect(
        capturedPosts(post.mock.calls.slice(before)),
        "the first permission's one replay"
      ).toEqual([sent]);
      const keeperAt = reloaded.findIndex((writes) => actionable(writes).length > 0);
      const keeper = reloaded[keeperAt];
      expect(keeper, "one copy keeps the text for Retry").toBeDefined();
      const retryBefore = post.mock.calls.length;
      holdNextSend(post);
      keeper?.retry(keeper.rows().find((row) => row.status === "refused")?.id ?? 0);
      await settle();
      expect(capturedPosts(post.mock.calls.slice(retryBefore)), "the Retry under its key").toEqual([
        sent,
      ]);
      const retried = copies[keeperAt]?.kept(sent.key);
      const permit = Reflect.get(retried as object, "replayPermit");
      expect(typeof permit, "the Retry grants a new replay permission").toBe("number");
      expect(permit).not.toBe(Reflect.get(tab.kept(sent.key) as object, "replayPermit"));
      for (const copy of later)
        copyStorage(copies[keeperAt]?.storage ?? copy.storage, copy.storage);
      const replayBefore = post.mock.calls.length;
      holdNextSend(post);
      holdNextSend(post);
      const pages = later.map((copy) => {
        const writes = new Writes(signedIn(login), copy.page(), memoryFiles());
        writes.resume(login);
        return writes;
      });
      await settle();
      expect(
        capturedPosts(post.mock.calls.slice(replayBefore)),
        "one replay of the Retry between two later copies"
      ).toEqual([sent]);
      expect(pages.flatMap((writes) => actionable(writes)).map(({ key }) => key)).toEqual([
        sent.key,
      ]);
    } finally {
      for (const copy of [...copies, ...later]) copy.close();
    }
  });
});

test.each(
  (["sign-out here", "sign-out in another tab"] as const).flatMap((operation) =>
    (["keeps", "refuses"] as const).map((fence) => [operation, fence] as const)
  )
)(
  "a copy of the tab that still holds its replay permission after another copy made the one replay sends nothing after %s with every listing refused, while the replay ledger %s the sign-out, and a sign-in again within 30 seconds",
  async (operation, fence) => {
    return inSearchTab(async (tab, post) => {
      const { sent } = await openInFlightSearch(tab, post);
      const copy = keptTab(tab.ledger);
      try {
        copyStorage(tab.storage, copy.storage);
        tab.ledger.refuseFences = fence === "refuses";
        const before = post.mock.calls.length;
        holdNextSend(post);
        const original = await reloadAs(tab, login, post);
        expect(original.posts, "the one replay by the other copy").toEqual([sent]);
        const signingOut = writesInTab(copy);
        const storage = traceStorage(copy.storage, undefined, (call) => call === "key");
        try {
          if (operation === "sign-out here") signingOut.signedOut(login);
          else signingOut.dropLogin(login);
          await settle();
        } finally {
          storage.restore();
        }
        expect(storage.refused).toContain("key");
        expect(
          copy.storage.getItem(`dispatch.write-replay:${sent.key}`),
          "the copy still holds its permission"
        ).not.toBeNull();
        const permit = Number(Reflect.get(copy.kept(sent.key) as object, "replayPermit"));
        const soon = spyOn(performance, "now").mockReturnValue(
          permit - performance.timeOrigin + 29_999
        );
        let again: ReloadedAndRetried;
        try {
          holdNextSend(post);
          again = await reloadAs(copy, login, post, true, true);
        } finally {
          soon.mockRestore();
        }
        expect(again.posts, `no second replay after ${operation} and a sign-in again`).toEqual([]);
        expect(again.again).toEqual([]);
        expect(again.rows).toEqual(["refused"]);
        expect(again.unsent).toEqual([{ ...keptSearch, key: sent.key }]);
        expect(again.retried, "its Retry sends it once under its key").toEqual([sent]);
        expect(capturedPosts(post.mock.calls.slice(before))).toEqual([sent, sent]);
      } finally {
        copy.close();
      }
    });
  }
);

test("a reload sends nothing on its own when the replay ledger refuses the take, and keeps the exact text for one Retry", async () => {
  return inSearchTab(async (tab, post) => {
    const { sent } = await openInFlightSearch(tab, post);
    tab.ledger.refuseTakes = true;
    holdNextSend(post);
    const reloaded = await reloadAs(tab, login, post, true, true);
    expect(tab.ledger.takes, "the reload asks the ledger").toBeGreaterThan(0);
    expect(reloaded.posts).toEqual([]);
    expect(reloaded.again).toEqual([]);
    expect(reloaded.rows).toEqual(["refused"]);
    expect(reloaded.unsent).toEqual([{ ...keptSearch, key: sent.key }]);
    expect(reloaded.retried).toEqual([sent]);
  });
});

test.each(["keeps its rows", "loses its rows"] as const)(
  "a reload that replays an in-flight Search Send uses up its replay permission, so a second reload while that replay is in flight sends nothing on its own when the replay ledger %s",
  async (ledger) => {
    return inSearchTab(async (tab, post) => {
      const { sent } = await openInFlightSearch(tab, post);
      const replaying = keptTab(tab.ledger);
      try {
        copyStorage(tab.storage, replaying.storage);
        const before = post.mock.calls.length;
        holdNextSend(post);
        new Writes(signedIn(login), replaying.page(), memoryFiles()).resume(login);
        await settle();
        expect(capturedPosts(post.mock.calls.slice(before)), "the one replay").toEqual([sent]);
        expect(
          replaying.storage.getItem(`dispatch.write-replay:${sent.key}`),
          "the replay leaves no stored permission"
        ).toBeNull();
        expect(
          Reflect.get(replaying.kept(sent.key) as object, "replayPermit"),
          "the replay leaves no permission in the saved request"
        ).toBeUndefined();
        if (ledger === "loses its rows") replaying.ledger.evict();
        holdNextSend(post);
        expect(
          await reloadAs(replaying, login, post, true),
          `a second reload while the replay is in flight, the ledger ${ledger}`
        ).toEqual({ posts: [], rows: ["refused"], again: [] });
      } finally {
        replaying.close();
      }
    });
  }
);

test.each(["keeps", "refuses"] as const)(
  "sign-out in another tab by a page that has not loaded an in-flight Search Send, when it can read neither the saved request nor its permission and every removal is refused, overwrites the permission with JSON null, so a sign-in again sends nothing on its own while the replay ledger %s the sign-out",
  async (fence) => {
    const trace = `sign-out in another tab with the saved request and its permission unread and every removal refused, while the ledger ${fence} the sign-out`;
    const result = await signOutInFlight("sign-out in another tab", {
      refuseEntryReads: true,
      refuseFence: fence === "refuses",
      refuseRemoval: true,
      refuseReplayReads: true,
      unloaded: true,
    });
    expect(result.refused).toEqual(expect.arrayContaining(["getItem", "removeItem"]));
    expect(result.permission, `the stored permission after ${trace}`).toBe("null");
    expectKeptForRetry(result, trace);
  }
);

test.each(
  unloadedSignOuts.flatMap((operation) =>
    (["keeps", "refuses"] as const).map((fence) => [operation, fence] as const)
  )
)(
  "%s by a page that has not loaded an in-flight Search Send, when the stage cannot be read, the permission can be neither removed nor overwritten and the saved request cannot be rewritten, removes the saved request, so a sign-in again sends nothing and shows no row while the replay ledger %s the sign-out",
  async (operation, fence) => {
    const trace = `${operation} with the stage unread, the permission neither removable nor writable and the saved request not writable, while the ledger ${fence} the sign-out`;
    const result = await signOutInFlight(operation, {
      refuseEntryWrites: true,
      refuseFence: fence === "refuses",
      refuseReplayRemoval: true,
      refuseReplayWrites: true,
      refuseStagedReads: true,
      unloaded: true,
    });
    expect(result.refused).toEqual(expect.arrayContaining(["getItem", "removeItem", "setItem"]));
    expect(result.savedRequest, `the saved request after ${trace}`).toBe(false);
    expectSignedOut(result, trace);
    expect(result.rows, `no row after ${trace}`).toEqual([]);
  }
);

test.each(["keeps", "refuses"] as const)(
  "sign-out in another tab by a page that has not loaded an in-flight Search Send, when every removal, every write of the permission and every JSON null over the saved request is refused, withdraws the permission from the saved request, so a sign-in again sends nothing on its own while the replay ledger %s the sign-out",
  async (fence) => {
    const trace = `sign-out in another tab with every removal, every permission write and every cancellation of the saved request refused, while the ledger ${fence} the sign-out`;
    const result = await signOutInFlight("sign-out in another tab", {
      refuseCancelWrites: true,
      refuseFence: fence === "refuses",
      refuseRemoval: true,
      refuseReplayWrites: true,
      unloaded: true,
    });
    expect(result.refused).toEqual(expect.arrayContaining(["removeItem", "setItem"]));
    expect(result.savedRequest, `the saved request after ${trace}`).toBe(true);
    expect(
      result.savedPermit,
      `the permission in the saved request after ${trace}`
    ).toBeUndefined();
    expectKeptForRetry(result, trace);
  }
);

test.each(["sign-out here", "sign-out elsewhere", "sign-in as someone else"] as const)(
  "%s while a reload waits for the replay ledger sends nothing and shows nothing once the ledger answers",
  async (operation) => {
    return inSearchTab(async (tab, post) => {
      const { sent } = await openInFlightSearch(tab, post);
      const reload = keptTab(tab.ledger);
      try {
        copyStorage(tab.storage, reload.storage);
        const answers: (() => void)[] = [];
        const take = reload.ledger.take.bind(reload.ledger);
        reload.ledger.take = (...args) => {
          const answer = take(...args);
          const { promise, resolve } = Promise.withResolvers<boolean>();
          answers.push(() => resolve(answer));
          return promise;
        };
        const before = post.mock.calls.length;
        holdNextSend(post);
        const writes = new Writes(signedIn(login), reload.page(), memoryFiles());
        writes.resume(login);
        await settle();
        expect(
          capturedPosts(post.mock.calls.slice(before)),
          "no POST before the ledger answers"
        ).toEqual([]);
        expect(answers.length, "the reload asked the ledger").toBe(1);
        if (operation === "sign-out here") writes.signedOut(login);
        else if (operation === "sign-out elsewhere") writes.dropLogin(login);
        else writes.signedIn("bob");
        for (const answer of answers.splice(0)) answer();
        await settle();
        expect(capturedPosts(post.mock.calls.slice(before)), `no POST after ${operation}`).toEqual(
          []
        );
        expect(writes.rows(), `no row after ${operation}`).toEqual([]);
        expect(
          reload.kept(sent.key),
          `the saved request is forgotten after ${operation}`
        ).toBeUndefined();
      } finally {
        reload.close();
      }
    });
  }
);

test.each(
  (["staged", "active and staged", "original and staged"] as const).flatMap((checkpoint) =>
    unloadedSignOuts.map((operation) => [operation, checkpoint] as const)
  )
)(
  "%s by a page that has not loaded the %s Search Retry keeps it from another person while storage refuses every listing",
  async (operation, checkpoint) => {
    return inSearchTab(async (tab, post) => {
      await openRetryCheckpoint(tab, checkpoint);
      const unloaded = writesInTab(tab);
      const storage = traceStorage(tab.storage, undefined, (call) => call === "key");
      try {
        if (operation === "sign-out here") unloaded.signedOut(login);
        else unloaded.dropLogin(login);
        await settle();
      } finally {
        storage.restore();
      }
      expect(storage.refused).toContain("key");
      const trace = `${operation} of an unloaded ${checkpoint} Retry with every listing refused`;
      expect(
        await reloadAs(tab, "bob", post),
        `nothing shown or sent to another person after ${trace}`
      ).toEqual({ posts: [], rows: [] });
      expect(await reloadAs(tab, login, post), `one unsent row after ${trace}`).toEqual({
        posts: [],
        rows: ["refused"],
      });
      expect(post).not.toHaveBeenCalled();
    });
  }
);

test("Discard of an interrupted Search Retry also cancels the original it replaces", async () => {
  return inSearchTab(async (tab, post) => {
    const { writes, source } = await openRetryCheckpoint(tab, "original and staged");
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => call === "removeItem" && name === source
    );
    let discarded: boolean;
    try {
      discarded = writes.discard(writes.rows()[0]?.id ?? 0);
    } finally {
      storage.restore();
    }
    expect(discarded).toBe(true);
    await checkReload(tab, writes, post, "Discard of an interrupted Retry");
    expect(post).not.toHaveBeenCalled();
  });
});

test("a failed Discard of a staged Search Retry keeps the stage for one deliberate Retry", async () => {
  return inSearchTab(async (tab, post) => {
    const { writes, stage } = await openRetryCheckpoint(tab, "staged");
    const [row] = writes.rows();
    const active = `dispatch.write:${row?.key}`;
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => (call === "getItem" || call === "setItem") && name === active
    );
    let discarded: boolean;
    try {
      discarded = writes.discard(row?.id ?? 0);
    } finally {
      storage.restore();
    }
    expect(discarded).toBe(false);
    expect(tab.storage.getItem(stage)).not.toBeNull();
    await checkReload(tab, writes, post, "failed Discard of a staged Retry");
    expect(post).not.toHaveBeenCalled();
    writes.retry(row?.id ?? 0);
    await settle();
    expect(
      capturedPosts(post.mock.calls).map(({ body, key }) => ({ key, words: wordsOf(body) }))
    ).toEqual([{ key: row?.key ?? "", words: "CORE-1: Exact deliberate Search text" }]);
  });
});

test("Discard of an interrupted Search Retry fails while the original it replaces cannot be cancelled", async () => {
  return inSearchTab(async (tab, post) => {
    const { writes, source } = await openRetryCheckpoint(tab, "original and staged");
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => (call === "removeItem" || call === "setItem") && name === source
    );
    let discarded: boolean;
    try {
      discarded = writes.discard(writes.rows()[0]?.id ?? 0);
    } finally {
      storage.restore();
    }
    expect(discarded).toBe(false);
    expect(actionable(writes)).toHaveLength(1);
    await checkReload(tab, writes, post, "failed Discard of an interrupted Retry", {
      sameKey: false,
    });
    expect(post).not.toHaveBeenCalled();
  });
});

test("Discard after reload also cancels the Search Retry staged under the row's key", async () => {
  return inSearchTab(async (tab, post) => {
    const { source, stage } = await openRetryCheckpoint(tab, "original and staged");
    const reloaded = writesInTab(tab);
    reloaded.resume(login);
    await settle();
    expect(actionable(reloaded).map((row) => `dispatch.write:${row.key}`)).toEqual([source]);
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => call === "removeItem" && name === stage
    );
    let discarded: boolean;
    try {
      discarded = reloaded.discard(
        reloaded.rows().find((row) => row.status === "refused")?.id ?? 0
      );
    } finally {
      storage.restore();
    }
    expect(discarded).toBe(true);
    await checkReload(tab, reloaded, post, "Discard after reload of an interrupted Retry");
    expect(post).not.toHaveBeenCalled();
  });
});

test.each(["staged", "active and staged", "original and staged"] as const)(
  "sign-out here cancels the %s Search Retry this page has not loaded when storage refuses deletion",
  async (checkpoint) => {
    return inSearchTab(async (tab, post) => {
      await openRetryCheckpoint(tab, checkpoint);
      const unloaded = writesInTab(tab);
      const storage = traceStorage(
        tab.storage,
        undefined,
        (call, name) => call === "removeItem" && /^dispatch\.write(-retry)?:/.test(`${name}`)
      );
      try {
        unloaded.signedOut(login);
        await settle();
      } finally {
        storage.restore();
      }
      await checkReload(tab, unloaded, post, `sign-out here of an unloaded ${checkpoint} Retry`);
      expect(post).not.toHaveBeenCalled();
    });
  }
);

test("a failed Discard of a waiting Search Retry leaves an earlier replay permission unused after reload", async () => {
  return inSearchTab(async (tab, post) => {
    const { writes, source } = await openRetryCheckpoint(tab, "waiting Retry");
    const key = writes.rows()[0]?.key ?? "";
    const marker = `dispatch.write-replay:${key}`;
    const at = performance.timeOrigin + performance.now();
    tab.storage.setItem(source, JSON.stringify({ ...(tab.kept(key) as object), replayPermit: at }));
    tab.storage.setItem(marker, JSON.stringify({ login, at }));
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => (call === "removeItem" || call === "setItem") && name === source
    );
    let discarded: boolean;
    try {
      discarded = writes.discard(writes.rows()[0]?.id ?? 0);
      writes.release(login);
      await settle();
    } finally {
      storage.restore();
    }
    expect(discarded).toBe(false);
    await checkReload(
      tab,
      writes,
      post,
      "failed Discard of a waiting Retry with a replay permission"
    );
    expect(post).not.toHaveBeenCalled();
  });
});

test("a retired-build Search refusal restored after reload is listed as kept without saving it again", async () => {
  return inSearchTab(async (tab, post) => {
    await openRetryCheckpoint(tab, "retired");
    const sentBefore = post.mock.calls.length;
    const reloaded = writesInTab(tab);
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => call === "setItem" && `${name}`.startsWith("dispatch.write:")
    );
    try {
      reloaded.resume(login);
      await settle();
    } finally {
      storage.restore();
    }
    expect(storage.refused, "no save of the restored refusal").toEqual([]);
    expect(post.mock.calls.length, "no POST after reload").toBe(sentBefore);
    expect(reloaded.rows()).toEqual([expect.objectContaining({ status: "refused", stored: true })]);
  });
});

test("signing in as someone else cancels their staged Search Retry when storage refuses deletion", async () => {
  return inSearchTab(async (tab, post) => {
    const { writes, stage } = await openRetryCheckpoint(tab, "staged");
    const storage = traceStorage(
      tab.storage,
      undefined,
      (call, name) => call === "removeItem" && name === stage
    );
    try {
      writes.signedIn("bob");
      await settle();
    } finally {
      storage.restore();
    }
    expect(writes.rows()).toEqual([]);
    await checkReload(tab, writes, post, "sign-in as someone else");
    expect(post).not.toHaveBeenCalled();
  });
});

async function openRetryCheckpoint(
  tab: KeptTab,
  checkpoint: RetryCheckpoint
): Promise<{ writes: Writes; source: string; stage: string }> {
  if (checkpoint === "waiting" || checkpoint === "waiting Retry") {
    return openWaitingSearch(tab, checkpoint === "waiting Retry");
  }
  const now = Date.now();
  const key = keyMinted(now);
  const source = `dispatch.write:${key}`;
  const stage = `dispatch.write-retry:${key}`;
  const draft = "Exact deliberate Search text";
  const body = `CORE-1: ${draft}`;
  expect(
    tab.page().keep({
      carried: "POST",
      detail: null,
      issue: "CORE-1",
      key,
      keyed: true,
      kind: "write",
      label: `“${draft}” to the agent on CORE-1`,
      login,
      made: "sent",
      presentation: "indicator",
      pressedAt: now,
      request: {
        method: "POST",
        path: "/api/v1/agents/planner/messages",
        body: { body, delivery: "aside" },
      },
      sent: true,
      state: {
        status: "refused",
        refusal:
          checkpoint === "retired"
            ? {
                beforeKey: true,
                kind: "api",
                code: "BUILD_RETIRED",
                message: "Reload this page",
                status: 410,
              }
            : { kind: "api", code: "MESSAGE_REFUSED", message: "Send refused", status: 422 },
      },
      target: null,
    })
  ).toBe(true);
  const writes = writesInTab(tab);
  writes.resume(login);
  await settle();
  const [refusedRow] = writes.rows();
  expect(refusedRow).toMatchObject({ key, status: "refused" });
  if (checkpoint !== "refused" && checkpoint !== "retired") {
    let originalKept = false;
    const storage = traceStorage(tab.storage, undefined, (call, name) => {
      if (call === "getItem") return originalKept && name === source;
      if (call === "setItem") {
        return (
          checkpoint === "staged" && `${name}`.startsWith("dispatch.write:") && name !== source
        );
      }
      if (call !== "removeItem") return false;
      if (checkpoint === "active and staged" && name === stage) return true;
      originalKept ||= checkpoint === "original and staged" && name === source;
      return checkpoint === "original and staged" && name === source;
    });
    try {
      writes.retry(refusedRow?.id ?? 0);
      await settle();
    } finally {
      storage.restore();
    }
    expect(tab.storage.getItem(source) === null).toBe(checkpoint !== "original and staged");
    expect(tab.storage.getItem(stage)).not.toBeNull();
    expect(actionable(writes)).toEqual([
      {
        key: expect.any(String),
        label: `“${draft}” to the agent on CORE-1`,
        body,
      },
    ]);
    expect(writes.rows()[0]?.key).not.toBe(key);
  }
  return { writes, source, stage };
}

test.each([true, false])(
  "Discard of a live staged Search Retry agrees with reload when deletion fails=%p",
  async (blocked) => {
    return inSearchTab(async (tab, post) => {
      const { writes, stage } = await openRetryCheckpoint(tab, "staged");
      const storage = traceStorage(
        tab.storage,
        undefined,
        (call, name) => blocked && call === "removeItem" && name === stage
      );
      let discarded: boolean;
      try {
        discarded = writes.discard(writes.rows()[0]?.id ?? 0);
      } finally {
        storage.restore();
      }
      await checkReload(tab, writes, post, "Discard of a live stage");
      expect(discarded).toBe(actionable(writes).length === 0);
      if (!blocked) expect(discarded).toBe(true);
      expect(post).not.toHaveBeenCalled();
    });
  }
);

const retryOperations = [
  "Discard",
  "Retry",
  "promotion",
  "sign-out here",
  "sign-out elsewhere",
  "sign-out in another tab",
  "reload",
] as const;
const retryCheckpoints = [
  "staged",
  "active and staged",
  "original and staged",
  "refused",
  "retired",
] as const;
const storageMethods = ["getItem", "setItem", "removeItem", "key"] as const;
type StorageCall = (typeof storageMethods)[number] | "length";

function traceStorage(
  storage: Storage,
  failAt?: number | ReadonlySet<number>,
  refuse: (call: StorageCall, name: unknown, value?: unknown) => boolean = () => false,
  run = 1
) {
  const calls: StorageCall[] = [];
  const refused: StorageCall[] = [];
  const faulted: StorageCall[] = [];
  const faultedAt: number[] = [];
  function record(call: StorageCall) {
    calls.push(call);
    const position = calls.length;
    const fails =
      typeof failAt === "number"
        ? position >= failAt && position < failAt + run
        : failAt?.has(position) === true;
    if (fails) {
      faulted.push(call);
      faultedAt.push(position);
      throw new DOMException(`Failed ${call}`, "UnknownError");
    }
  }
  const length = Object.getOwnPropertyDescriptor(storage, "length") as PropertyDescriptor;
  Object.defineProperty(storage, "length", {
    configurable: true,
    get() {
      record("length");
      return length.get?.call(storage);
    },
  });
  const methods = storageMethods.map((call) => {
    const original = storage[call] as (...args: unknown[]) => unknown;
    return spyOn(storage, call).mockImplementation(((...args: unknown[]) => {
      record(call);
      if (refuse(call, args[0], args[1])) {
        refused.push(call);
        const name = call === "setItem" ? "QuotaExceededError" : "UnknownError";
        throw new DOMException(`Refused ${call}`, name);
      }
      return original.apply(storage, args);
    }) as (typeof storage)[typeof call]);
  });
  return {
    calls,
    refused,
    faulted,
    faultedAt,
    restore() {
      for (const method of methods) method.mockRestore();
      Object.defineProperty(storage, "length", length);
    },
  };
}

function capturedPosts(calls: readonly Parameters<typeof api.send>[]): RetryPost[] {
  return calls.map(([request, bounds]) => ({
    key: bounds.key,
    path: request.path,
    body: request.body,
  }));
}

function unrecordedRefusal(tab: KeptTab, post: RetryPost | undefined): RetryPost | undefined {
  if (post === undefined) return undefined;
  const kept = tab.kept(post.key) as
    | {
        readonly state?: { readonly status: string };
        readonly request?: { readonly body: unknown } | null;
      }
    | null
    | undefined;
  return kept !== null &&
    kept !== undefined &&
    kept.state?.status !== "refused" &&
    kept.request != null &&
    wordsOf(kept.request.body) === wordsOf(post.body)
    ? post
    : undefined;
}

async function exploreRetryOperation(
  checkpoint: RetryCheckpoint,
  operation: RetryOperation,
  failAt?: number,
  blockDeletion = false
) {
  const tab = keptTab();
  const post = spyOn(api, "send").mockImplementation(async (request, bounds) => {
    bounds.sent?.(request);
    throw refused();
  });
  const posts = () => capturedPosts(post.mock.calls);
  const trace = `${checkpoint} → ${operation}${blockDeletion ? " with deletion blocked" : ""}, storage call ${failAt ?? "none"}`;
  try {
    const setup = await openRetryCheckpoint(tab, checkpoint);
    let { writes } = setup;
    expect(post).not.toHaveBeenCalled();
    const waiting = checkpoint === "waiting" || checkpoint === "waiting Retry";
    const sameKey = checkpoint !== "original and staged";
    if (!waiting) await checkReload(tab, writes, post, `setup for ${trace}`, { sameKey });
    const id = writes.rows()[0]?.id ?? 0;
    const blockedRemoval = !blockDeletion
      ? undefined
      : checkpoint === "original and staged"
        ? setup.source
        : waiting || checkpoint === "active and staged"
          ? `dispatch.write:${writes.rows()[0]?.key}`
          : setup.stage;
    const otherTab = operation === "sign-out in another tab" ? writesInTab(tab) : undefined;
    const storage = traceStorage(
      tab.storage,
      failAt,
      (call, name) => call === "removeItem" && name === blockedRemoval
    );
    let discarded = false;
    try {
      switch (operation) {
        case "Retry":
        case "promotion":
          writes.retry(id);
          break;
        case "Discard":
          discarded = writes.discard(id);
          if (waiting) writes.release(login);
          break;
        case "sign-out here":
          writes.signedOut(login);
          break;
        case "sign-out elsewhere":
          writes.dropLogin(login);
          break;
        case "sign-out in another tab":
          writes = otherTab ?? writes;
          writes.dropLogin(login);
          break;
        case "reload":
          writes = writesInTab(tab);
          writes.resume(login);
          break;
      }
      await settle();
    } finally {
      storage.restore();
    }
    if (operation !== "Retry" && operation !== "promotion") {
      expect(post, `no automatic POST during ${trace}`).not.toHaveBeenCalled();
    }
    const faulted = failAt !== undefined || blockDeletion;
    if (operation === "Retry" || operation === "promotion") {
      if (!faulted) expect(posts().length, `one POST on the first press in ${trace}`).toBe(1);
      if (posts().length === 0) {
        await checkReload(tab, writes, post, `${trace} before the second press`, { sameKey });
        writes.retry(writes.rows().find((row) => row.status === "refused")?.id ?? 0);
        await settle();
      }
      expect(posts().length, `one deliberate POST after ${trace}`).toBe(1);
    }
    await checkReload(tab, writes, post, trace, {
      unrecorded: failAt !== undefined ? unrecordedRefusal(tab, posts()[0]) : undefined,
      sameKey,
    });
    if (operation === "Discard") {
      if (failAt === undefined) expect(discarded, `Discard succeeds in ${trace}`).toBe(true);
      expect(discarded, `no Discard success that reload undoes after ${trace}`).toBe(
        actionable(writes).length === 0
      );
    }
    return storage.calls;
  } finally {
    post.mockRestore();
    tab.close();
  }
}

test("generated Search Retry recovery covers each storage call across Discard, promotion, sign-out and reload", async () => {
  const coverage = new Set<StorageCall>();
  let injected = 0;
  async function sweep(
    checkpoint: RetryCheckpoint,
    operation: RetryOperation,
    blockDeletion = false
  ) {
    const calls = await exploreRetryOperation(checkpoint, operation, undefined, blockDeletion);
    expect(calls.length, `${checkpoint} → ${operation} storage calls`).toBeGreaterThan(0);
    const positions = calls.map((call, index) => ({ call, index }));
    if (checkpoint === "staged" && operation === "Discard") {
      positions.sort(
        (left, right) => Number(right.call === "removeItem") - Number(left.call === "removeItem")
      );
    }
    for (const { call, index } of positions) {
      const observed = await exploreRetryOperation(checkpoint, operation, index + 1, blockDeletion);
      expect(observed[index], `${checkpoint} → ${operation} at call ${index + 1}`).toBe(call);
      coverage.add(call);
      injected += 1;
    }
  }
  for (const checkpoint of retryCheckpoints) {
    for (const operation of retryOperations) {
      const staged = checkpoint !== "refused" && checkpoint !== "retired";
      if ((operation === "Retry" && staged) || (operation === "promotion" && !staged)) continue;
      await sweep(checkpoint, operation);
    }
  }
  await sweep("staged", "Discard", true);
  await sweep("staged", "sign-out here", true);
  await sweep("staged", "sign-out elsewhere", true);
  await sweep("active and staged", "sign-out here", true);
  await sweep("active and staged", "sign-out elsewhere", true);
  await sweep("staged", "sign-out in another tab", true);
  await sweep("active and staged", "sign-out in another tab", true);
  await sweep("original and staged", "Discard", true);
  await sweep("original and staged", "promotion", true);
  await sweep("original and staged", "sign-out here", true);
  await sweep("original and staged", "sign-out elsewhere", true);
  await sweep("original and staged", "sign-out in another tab", true);
  await sweep("waiting", "Discard");
  await sweep("waiting", "Discard", true);
  await sweep("waiting Retry", "Discard");
  await sweep("waiting Retry", "Discard", true);
  expect(coverage).toEqual(new Set([...storageMethods, "length"]));
  if (process.env.DISPATCH_CUSTODY_SEEDS !== undefined) {
    console.info({ searchStorageFaultsInjected: injected });
  }
});
