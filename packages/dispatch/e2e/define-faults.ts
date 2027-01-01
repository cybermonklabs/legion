import { writeFile } from "node:fs/promises";
import { setTimeout as delay } from "node:timers/promises";
import { IDEMPOTENCY_LEASE_MS } from "@legion/contracts/dispatch-api-limits";

import { FIRST_BACKOFF_MS, KEYED_SEND_ATTEMPT_MS } from "../web/src/features/writes/keyed-write";
import { setLiveSessions } from "./agents";
import { baseUrl } from "./api";
import {
  DEFINE_PROMPT,
  defineRule,
  definingBlockLink,
  openSurface,
  seedProject,
  seedSurface,
  selectWords,
  TESTER,
} from "./ask-card";
import type { FakeModelRequest, FakeModelRule } from "./fake-model";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { processPinCookie } from "./harness-processes";
import { forgetKilledProcess, liveProcesses } from "./killed-process";
import { killProcess } from "./process-control";
import { sql } from "./psql";
import type { ProxiedRequest } from "./round-robin-proxy";
import { sqlLiteral } from "./seed";
import { type Browser, expect, type Locator, type Page, type TestInfo } from "./test";
import { asUser } from "./users";

const WORDS = "audit";
const MEANING = "The check that compares each ledger row with its mirror before the ledger moves.";
const DEFINING = `Defining “${WORDS}”…`;
const FAILED = "Dispatch could not define these words.";
const DEFINITIONS_PATH = "/api/v2/definitions";
const BOUND_MS = 150_000;
const HELD_DEFINE_TEST_BOUND_MS = 10_000;
const HELD_DEFINE_END_TOLERANCE_MS = 3_000;
const usesHeldDefineTestBound =
  process.env.DISPATCH_TEST_DEFINE_BOUND?.trim() === `${HELD_DEFINE_TEST_BOUND_MS / 1_000}s`;
const WATCH_MS = 210_000;
const RELEASE_BY_MS = WATCH_MS + 60_000;
export const DEFINE_ROW_TIMEOUT_MS = RELEASE_BY_MS + 60_000;
const AFTER_ANSWER_MS = 30_000;
const AGAIN_MS = 35_000;
const PAST_MS = 1_000;
const EVENT_MS = 15_000;
const POLL_MS = 250;
const SCHEMA = "define_fault";
const RECORD_SLOTS = 256;
const NOW_MS = "floor(extract(epoch from clock_timestamp()) * 1000)::bigint";

type Fields = Record<string, unknown>;
export type DefineCase = "a" | "b" | "c" | "d" | "e" | "f" | "g" | "h" | "i";

type Hold = "model" | "insert" | "sleep";
const HOLDS: Partial<Record<DefineCase, Hold>> = {
  a: "model",
  d: "insert",
  e: "sleep",
  h: "sleep",
  i: "insert",
};

const HOLD_MS: Partial<Record<DefineCase, number>> = {
  a: 40_000,
  d: 45_000,
  i: KEYED_SEND_ATTEMPT_MS + 5_000,
};

interface Entry {
  readonly at: number;
  readonly clock: "page" | "real";
  readonly kind: string;
  readonly detail: unknown;
}

class PageClock {
  private readonly offsets: { readonly at: number; readonly offset: number }[] = [];

  constructor(private readonly page: Page) {}

  now(): Promise<number> {
    return this.page.evaluate(() => Date.now());
  }

  async calibrate(): Promise<void> {
    const before = Date.now();
    const page = await this.now();
    const after = Date.now();
    this.offsets.push({ at: after, offset: page - (before + after) / 2 });
  }

  async jumpTo(to: number): Promise<void> {
    const from = await this.now();
    if (to <= from) return;
    await this.page.clock.fastForward(to - from);
    await this.calibrate();
  }

  async runFor(ms: number): Promise<void> {
    await this.page.clock.runFor(ms);
    await this.calibrate();
  }

  async pauseAt(to: number): Promise<void> {
    await this.page.clock.pauseAt(to);
    await this.calibrate();
  }

  async resume(): Promise<void> {
    await this.page.clock.resume();
    await this.calibrate();
  }

  toPage(at: number): number {
    const before = this.offsets.filter((reading) => reading.at <= at);
    return at + ((before.at(-1) ?? this.offsets[0])?.offset ?? 0);
  }
}

class Timeline {
  readonly entries: Entry[] = [];
  pressedAt: number | undefined;

  constructor(private readonly clock: PageClock) {}

  add(kind: string, detail: unknown, at = Date.now()): void {
    this.entries.push({ at, clock: "real", detail, kind });
  }

  page(kind: string, detail: unknown, at: number): void {
    this.entries.push({ at, clock: "page", detail, kind });
  }

  since(at: number | undefined): number | null {
    return at === undefined || this.pressedAt === undefined ? null : at - this.pressedAt;
  }

  sinceReal(at: number | undefined): number | null {
    return at === undefined ? null : this.since(this.clock.toPage(at));
  }

  json(): unknown[] {
    return this.entries
      .map(({ at, clock, detail, kind }) => ({
        at: clock === "page" ? at : this.clock.toPage(at),
        clock,
        detail,
        kind,
      }))
      .sort((a, b) => a.at - b.at)
      .map(({ at, clock, detail, kind }) => ({ clock, detail, kind, t: this.since(at) }));
  }
}

interface Send {
  readonly at: number;
  readonly key: string | undefined;
  readonly method: string;
  readonly path: string;
  readonly body: string | null;
  answeredAt?: number;
  status?: number;
  answer?: string;
  failedAt?: number;
  failure?: string;
}

interface UiSnapshot {
  readonly at: number;
  readonly popover: null | {
    readonly text: string;
    readonly paragraphs: string[];
    readonly defining: boolean;
    readonly reason: string | null;
    readonly answer: "definition" | "failure" | null;
  };
  readonly pending: string[];
  readonly cards: {
    readonly role: string | null;
    readonly label: string | null;
    readonly text: string;
  }[];
}

interface BrowserEvidence {
  readonly presses: number[];
  readonly ui: UiSnapshot[];
  readonly sends: Send[];
}

async function watchPage(page: Page): Promise<void> {
  await page.evaluate(
    ({ defining, definitionsPath, failed, meaning }) => {
      const evidence: BrowserEvidence = { presses: [], sends: [], ui: [] };
      const reads: Promise<void>[] = [];
      Object.assign(window, { __defineEvidence: evidence, __defineReads: reads });
      const visible = (element: Element): element is HTMLElement =>
        element instanceof HTMLElement &&
        element.getClientRects().length > 0 &&
        getComputedStyle(element).visibility !== "hidden";
      const text = (element: HTMLElement) => element.innerText.trim();
      let previous = "";
      const record = () => {
        const panel = document.querySelector("[data-define-popover]");
        const paragraphs =
          panel === null ? [] : [...panel.querySelectorAll("p")].filter(visible).map(text);
        const shown = panel !== null && visible(panel);
        const failure = paragraphs.some((paragraph) => paragraph.startsWith(failed));
        const cards = [
          ...document.querySelectorAll(
            '[data-ask-card], [role="alert"], [role="status"], [aria-label="Pending changes"]'
          ),
        ]
          .filter(visible)
          .map((element) => ({
            label: element.getAttribute("aria-label"),
            role: element.getAttribute("role"),
            text: text(element),
          }));
        const snapshot: UiSnapshot = {
          at: Date.now(),
          cards,
          pending: cards
            .filter((card) => card.label === "Pending changes")
            .map((card) => card.text),
          popover: !shown
            ? null
            : {
                answer: paragraphs.includes(meaning) ? "definition" : failure ? "failure" : null,
                defining: [...panel.querySelectorAll('[role="status"]')].some(
                  (element) =>
                    visible(element) &&
                    element.getAttribute("aria-label") === defining &&
                    text(element) === defining
                ),
                paragraphs,
                reason: failure ? (paragraphs[1] ?? null) : null,
                text: text(panel),
              },
        };
        const json = JSON.stringify({ ...snapshot, at: 0 });
        if (json !== previous) evidence.ui.push(snapshot);
        previous = json;
      };
      document.addEventListener(
        "keydown",
        (event) => {
          if (event.key === "d" && !event.ctrlKey && !event.altKey && !event.metaKey) {
            evidence.presses.push(Date.now());
          }
        },
        true
      );
      new MutationObserver(record).observe(document.body, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
      record();
      const keys = new Set<string>();
      window.fetch = new Proxy(window.fetch, {
        apply(target, thisArg, args: Parameters<typeof fetch>) {
          const [input, init] = args;
          const request = input instanceof Request ? input : undefined;
          const path = new URL(request?.url ?? String(input), location.href).pathname;
          const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
          const key =
            new Headers(init?.headers ?? request?.headers).get("idempotency-key") ?? undefined;
          if (path === definitionsPath && method === "POST" && key !== undefined) keys.add(key);
          if (path !== definitionsPath && (key === undefined || !keys.has(key))) {
            return Reflect.apply(target, thisArg, args);
          }
          const send: Send = {
            at: Date.now(),
            body: typeof init?.body === "string" ? init.body : null,
            key,
            method,
            path,
          };
          evidence.sends.push(send);
          const answer: Promise<Response> = Reflect.apply(target, thisArg, args);
          answer.then(
            (response) => {
              send.answeredAt = Date.now();
              send.status = response.status;
              reads.push(
                response
                  .clone()
                  .text()
                  .then(
                    (body) => {
                      send.answer = body;
                    },
                    (error: unknown) => {
                      send.answer = `body unreadable: ${String(error)}`;
                    }
                  )
              );
            },
            (error: unknown) => {
              send.failedAt = Date.now();
              send.failure = error instanceof Error ? error.message : String(error);
            }
          );
          return answer;
        },
      });
    },
    { defining: DEFINING, definitionsPath: DEFINITIONS_PATH, failed: FAILED, meaning: MEANING }
  );
}

function pageEvidence(page: Page, settled = false): Promise<BrowserEvidence> {
  return page.evaluate(async (settled) => {
    const own = window as typeof window & {
      __defineEvidence?: BrowserEvidence;
      __defineReads?: Promise<void>[];
    };
    if (settled) await Promise.all(own.__defineReads ?? []);
    return own.__defineEvidence ?? { presses: [], sends: [], ui: [] };
  }, settled);
}

interface InsertRecord {
  readonly n: number;
  readonly enteredAt: number;
  readonly leftAt: number | null;
  readonly cancelledAt: number | null;
  readonly refusedAt: number | null;
  readonly pid: number;
  readonly transactionOpen: boolean;
  readonly held: boolean;
  readonly action: "hold" | "refuse";
  endedAt?: number;
  endedNoLaterThan?: number;
  endedBy?: "slept" | "cancelled" | "ended";
}

interface TriggerRecord {
  readonly at: number;
  readonly attempts: number;
  readonly inserts: InsertRecord[];
}

interface Fault {
  readonly record: () => Promise<TriggerRecord>;
  readonly remove: () => Promise<void>;
  readonly releaseAnswer?: () => Promise<void>;
  readonly releaseHold?: () => Promise<void>;
}

async function installTrigger(
  letter: DefineCase,
  askId: string,
  timeline: Timeline
): Promise<Fault> {
  const table = letter === "g" ? "request_keys" : "definitions";
  const action = letter === "f" || letter === "i" ? "refuse" : "hold";
  const seconds = action === "hold" && letter !== "d" ? 200 : null;
  const watchTransaction = letter === "e" || letter === "h";
  const transactionMicros = (timestamp: string) =>
    `(extract(epoch from ${timestamp}) * 1000000)::bigint`;
  const released = `${SCHEMA}.released`;
  const condition =
    letter === "g"
      ? `old.status is null and new.status is not null and new.method = 'POST' and new.path = '${DEFINITIONS_PATH}'`
      : `new.ask_id::text = ${sqlLiteral(askId)}`;
  await sql(
    "begin",
    `create schema ${SCHEMA}`,
    `create sequence ${SCHEMA}.attempts`,
    `create sequence ${released}`,
    `do $$ begin
      for n in 1..${RECORD_SLOTS} loop
        execute format('create sequence ${SCHEMA}.entered_%s minvalue 0 start 0', n);
        execute format('create sequence ${SCHEMA}.left_%s minvalue 0 start 0', n);
        execute format('create sequence ${SCHEMA}.cancelled_%s minvalue 0 start 0', n);
        execute format('create sequence ${SCHEMA}.refused_%s minvalue 0 start 0', n);
        execute format('create sequence ${SCHEMA}.pid_%s minvalue 0 start 0', n);
        ${watchTransaction ? `execute format('create sequence ${SCHEMA}.transaction_%s minvalue 0 start 0', n);` : ""}
      end loop;
    end $$`,
    `create function ${SCHEMA}.fault() returns trigger language plpgsql as $$
      declare n bigint;
      begin
        if ${condition} then
          n := nextval('${SCHEMA}.attempts');
          perform setval(format('${SCHEMA}.entered_%s', n)::regclass, ${NOW_MS});
          perform setval(format('${SCHEMA}.pid_%s', n)::regclass, pg_backend_pid());
          ${
            watchTransaction
              ? `perform setval(format('${SCHEMA}.transaction_%s', n)::regclass, ${transactionMicros("transaction_timestamp()")});`
              : ""
          }
          ${
            letter === "i"
              ? `loop
            exit when (select is_called from ${released});
            perform pg_sleep(0.05);
          end loop;`
              : ""
          }
          ${
            action === "refuse"
              ? `begin
            raise exception 'the database refuses this definitions write';
          exception when raise_exception then
            perform setval(format('${SCHEMA}.refused_%s', n)::regclass, ${NOW_MS});
            raise;
          end;`
              : `begin
            ${
              seconds === null
                ? `loop
              exit when (select is_called from ${released});
              perform pg_sleep(0.05);
            end loop;`
                : `perform pg_sleep(${seconds});`
            }
          exception when query_canceled then
            perform setval(format('${SCHEMA}.cancelled_%s', n)::regclass, ${NOW_MS});
            raise;
          end;
          perform setval(format('${SCHEMA}.left_%s', n)::regclass, ${NOW_MS});`
          }
        end if;
        return new;
      end $$`,
    `create trigger define_fault before ${letter === "g" ? "update" : "insert"} on ${table}
      for each row execute function ${SCHEMA}.fault()`,
    "commit"
  );
  timeline.add("trigger-installed", {
    action,
    releasedBy: action === "refuse" ? null : seconds === null ? "row" : "sleep or Dispatch",
    seconds,
    table,
  });
  const lastHeldAt = new Map<number, number>();
  const polledEnd = new Map<number, { lastHeldAt: number; firstGoneAt: number }>();
  let fixtureEndsSleepers = false;
  const record = async (): Promise<TriggerRecord> => {
    const read = JSON.parse(
      await sql(`select json_build_object(
      'at', ${NOW_MS},
      'attempts', (select case when is_called then last_value else 0 end from ${SCHEMA}.attempts),
      'inserts', coalesce((select json_agg(json_build_object(
        'n', n, 'enteredAt', e.last_value, 'leftAt', l.last_value, 'pid', p.last_value,
        'cancelledAt', c.last_value, 'refusedAt', r.last_value,
        'transactionOpen', a.pid is not null,
        'held', coalesce(a.state = 'active' and a.wait_event = 'PgSleep', false)
          ${watchTransaction ? "and l.last_value is null and c.last_value is null" : ""},
        'action', '${action}') order by n)
        from generate_series(1, ${RECORD_SLOTS}) n
        join pg_sequences e on e.schemaname = '${SCHEMA}' and e.sequencename = 'entered_' || n
        join pg_sequences l on l.schemaname = '${SCHEMA}' and l.sequencename = 'left_' || n
        join pg_sequences c on c.schemaname = '${SCHEMA}' and c.sequencename = 'cancelled_' || n
        join pg_sequences r on r.schemaname = '${SCHEMA}' and r.sequencename = 'refused_' || n
        join pg_sequences p on p.schemaname = '${SCHEMA}' and p.sequencename = 'pid_' || n
        ${watchTransaction ? `join pg_sequences x on x.schemaname = '${SCHEMA}' and x.sequencename = 'transaction_' || n` : ""}
        left join pg_stat_activity a on a.pid = p.last_value
          ${watchTransaction ? `and ${transactionMicros("a.xact_start")} = x.last_value` : "and a.state = 'active'"}
        where e.last_value is not null), '[]'::json))`)
    ) as TriggerRecord;
    const observedAt = Date.now();
    for (const insert of read.inserts) {
      const heldAt = lastHeldAt.get(insert.n);
      const sleepEndedWithoutMarker =
        insert.leftAt === null && insert.cancelledAt === null && insert.refusedAt === null;
      if (insert.held) {
        lastHeldAt.set(insert.n, read.at);
        polledEnd.delete(insert.n);
      } else if (
        heldAt !== undefined &&
        !fixtureEndsSleepers &&
        (watchTransaction ? !insert.transactionOpen : sleepEndedWithoutMarker) &&
        !polledEnd.has(insert.n)
      ) {
        polledEnd.set(insert.n, { lastHeldAt: heldAt, firstGoneAt: observedAt });
      }
      const polled = polledEnd.get(insert.n);
      insert.endedAt = insert.leftAt ?? insert.cancelledAt ?? polled?.lastHeldAt;
      insert.endedNoLaterThan = polled?.firstGoneAt;
      insert.endedBy =
        insert.leftAt !== null
          ? "slept"
          : insert.cancelledAt !== null
            ? "cancelled"
            : polled !== undefined
              ? "ended"
              : undefined;
    }
    return read;
  };
  const endSleepers = async () => {
    const current = await record();
    fixtureEndsSleepers = true;
    const pids = current.inserts.filter((insert) => insert.held).map((insert) => insert.pid);
    if (pids.length > 0) {
      timeline.add(
        "trigger-backends-ended",
        JSON.parse(
          await sql(
            `select json_agg(json_build_object('pid', pid, 'ended', pg_terminate_backend(pid)))
          from pg_stat_activity where pid in (${pids.join(",")}) and wait_event = 'PgSleep'`
          )
        )
      );
    }
  };
  const dropTrigger = async () => {
    await endSleepers();
    await sql(`drop trigger if exists define_fault on ${table}`);
  };
  return {
    record,
    releaseAnswer:
      letter !== "g"
        ? undefined
        : async () => {
            await dropTrigger();
            timeline.add("answer-trigger-dropped", {});
          },
    releaseHold:
      (action === "hold" && seconds === null) || letter === "i"
        ? async () => {
            await sql(`select setval('${released}', 1)`);
          }
        : undefined,
    remove: async () => {
      await dropTrigger();
      await sql(`drop schema ${SCHEMA} cascade`);
    },
  };
}

async function definitions(askId: string): Promise<Fields[]> {
  const out = await sql(`select row_to_json(d) from definitions d
    where ask_id::text = ${sqlLiteral(askId)} order by created_at`);
  return out
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Fields);
}

async function lapseDefinitionLease(
  login: string,
  key: string,
  definitionId: string,
  timeline: Timeline
): Promise<void> {
  const identity = `login = ${sqlLiteral(login)} and idempotency_key = ${sqlLiteral(key)}`;
  const row = JSON.parse(
    await sql(`select coalesce((select json_build_object(
      'method', method, 'path', path, 'status', status, 'committedAt', committed_at,
      'leasedAt', leased_at, 'definitionId', recovery->>'definition_id')
      from request_keys where ${identity}), 'null'::json)`)
  ) as Fields | null;
  timeline.add("definition-key-before-lease-lapse", { key, login, row });
  expect(
    row,
    `(g) Define key ${key} held a committed definition but no answer after SIGKILL`
  ).toEqual({
    committedAt: expect.any(String),
    definitionId,
    leasedAt: expect.any(String),
    method: "POST",
    path: DEFINITIONS_PATH,
    status: null,
  });
  const leasedAt = await sql(`with lapsed as (
    update request_keys
    set leased_at = now() - make_interval(secs => ${IDEMPOTENCY_LEASE_MS / 1_000 + 1})
    where ${identity} and method = 'POST' and path = '${DEFINITIONS_PATH}'
      and status is null and committed_at is not null and leased_at is not null
      and recovery->>'definition_id' = ${sqlLiteral(definitionId)}
    returning leased_at
  ) select leased_at from lapsed`);
  expect(leasedAt, `(g) the pending lease for Define key ${key} was aged`).not.toBe("");
  timeline.add("definition-key-lease-lapsed", { definitionId, key, leasedAt, login });
}

function rulesFor(letter: DefineCase, link: string): FakeModelRule[] {
  if (letter === "b" || letter === "c") {
    return [
      { reply: { status: letter === "b" ? 429 : 500, text: "the model refuses this definition" } },
    ];
  }
  const rule = defineRule(WORDS, MEANING, [link]);
  return [HOLDS[letter] === "model" ? { ...rule, reply: { ...rule.reply, held: true } } : rule];
}

async function defineCalls(): Promise<FakeModelRequest[]> {
  return (await modelRequests()).filter((call) => call.text.includes(DEFINE_PROMPT));
}

export async function routedRequests(
  method: "GET" | "POST",
  path: string
): Promise<ProxiedRequest[]> {
  const response = await fetch(`${baseUrl}/_proxy/requests`);
  expect(response.ok).toBe(true);
  return ((await response.json()) as ProxiedRequest[]).filter(
    (request) => request.method === method && request.path === path
  );
}

interface Drive {
  heldSeen?: { readonly page: number; readonly real: number };
  released?: { readonly page: number; readonly real: number };
  secondPress?: { readonly before: number; readonly after: number };
  heldAtSecondPress?: TriggerRecord;
}

async function driveFault(
  letter: DefineCase,
  page: Page,
  clock: PageClock,
  question: Locator,
  fault: Fault | undefined,
  pressedAt: number,
  timeline: Timeline,
  drive: Drive
): Promise<void> {
  const hold = HOLDS[letter];
  if (hold === undefined) return;
  await expect
    .poll(
      async () =>
        hold === "model"
          ? (await defineCalls()).some((call) => call.answeredAt === undefined)
          : ((await fault?.record())?.inserts.some((insert) => insert.held) ?? false),
      {
        message: `(${letter}) the ${hold === "model" ? "stand-in" : "trigger"} holds the Define`,
        timeout: EVENT_MS,
      }
    )
    .toBe(true);
  drive.heldSeen = { page: await clock.now(), real: Date.now() };
  timeline.add("hold-seen", { hold }, drive.heldSeen.real);
  if (hold === "model") {
    await expect.poll(async () => (await pageEvidence(page)).sends[0]?.status).toBe(201);
  } else {
    const firstSent = (await pageEvidence(page)).sends[0]?.at ?? pressedAt;
    await clock.jumpTo(firstSent + KEYED_SEND_ATTEMPT_MS + PAST_MS);
    await clock.runFor(FIRST_BACKOFF_MS);
    await expect
      .poll(
        async () =>
          (await pageEvidence(page)).sends.filter(
            (send) => send.method === "POST" && send.path === DEFINITIONS_PATH
          )[1]?.status ?? null,
        {
          message: `(${letter}) the held insert caused a retry under the same key`,
          timeout: EVENT_MS,
        }
      )
      .not.toBeNull();
  }
  if (letter === "h") {
    await clock.pauseAt(pressedAt + AGAIN_MS - PAST_MS);
    await selectWords(question, WORDS);
    await clock.runFor(PAST_MS);
    const before = Date.now();
    await page.keyboard.press("d");
    drive.secondPress = { after: Date.now(), before };
    await clock.resume();
    drive.heldAtSecondPress = await fault?.record();
    timeline.add("trigger-at-second-press", drive.heldAtSecondPress);
  }
  const holdMs = HOLD_MS[letter];
  if (holdMs === undefined) {
    await clock.jumpTo(pressedAt + BOUND_MS - PAST_MS);
    return;
  }
  await clock.jumpTo(drive.heldSeen.page + holdMs);
  drive.released = { page: await clock.now(), real: Date.now() };
  timeline.add("hold-released", { hold }, drive.released.real);
  if (hold === "model") {
    expect(
      await releaseModelCalls(),
      `(${letter}) the stand-in held the Define call until the row let it go`
    ).toBeGreaterThan(0);
  } else {
    await fault?.releaseHold?.();
  }
}

export async function checkDefineEnds(
  browser: Browser,
  testInfo: TestInfo,
  letter: DefineCase
): Promise<void> {
  const attached: Fields = { case: letter, words: WORDS };
  await seedProject();
  const seeded = await seedSurface("inbox row");
  await setLiveSessions([TESTER]);
  const { link } = await definingBlockLink(seeded);
  await setModelRules(rulesFor(letter, link));
  const alice = await asUser(browser, "alice");
  let fault: Fault | undefined;
  let lastFault: TriggerRecord | undefined;
  let ui: BrowserEvidence = { presses: [], sends: [], ui: [] };
  let calls: readonly FakeModelRequest[] = [];
  const drive: Drive = {};
  const page = await alice.newPage();
  const clock = new PageClock(page);
  const timeline = new Timeline(clock);
  let killedAt: number | undefined;
  let liveAtKill: string[] = [];
  let killedAtDatabase: string | undefined;
  let heldBeforeKill: TriggerRecord | undefined;
  try {
    if (letter === "g") {
      await alice.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
    }
    await page.clock.install();
    const hand = await openSurface(page, "inbox row", seeded);
    await hand.grab();
    await selectWords(hand.question, WORDS);
    if (["d", "e", "f", "g", "h", "i"].includes(letter)) {
      fault = await installTrigger(letter, seeded.askId, timeline);
    }
    await watchPage(page);
    await clock.calibrate();
    const pressedReal = Date.now();
    await page.keyboard.press("d");
    ui = await pageEvidence(page);
    timeline.pressedAt = ui.presses[0];
    if (timeline.pressedAt === undefined) throw new Error("the page recorded no Define keydown");
    const pressedAt = timeline.pressedAt;
    await driveFault(letter, page, clock, hand.question, fault, pressedAt, timeline, drive);
    let answered: UiSnapshot | undefined;
    let answerSeen: number | undefined;
    let heldAfterAnswer = false;
    let lastFaultJson = "";
    for (;;) {
      ui = await pageEvidence(page);
      if (answered === undefined) {
        answered = ui.ui.find(
          (snapshot) =>
            snapshot.at >= pressedAt &&
            snapshot.popover !== null &&
            snapshot.popover.answer !== null
        );
        if (answered !== undefined) answerSeen = Date.now();
      }
      if (fault !== undefined) {
        lastFault = await fault.record();
        if (
          letter === "e" &&
          answerSeen !== undefined &&
          !heldAfterAnswer &&
          lastFault.inserts[0]?.held
        ) {
          heldAfterAnswer = true;
          timeline.add("trigger-held-after-answer", lastFault, lastFault.at);
        }
        const json = JSON.stringify(lastFault.inserts);
        if (json !== lastFaultJson) {
          timeline.add("trigger-record", lastFault, lastFault.at);
          lastFaultJson = json;
        }
      }
      if (
        letter === "g" &&
        killedAt === undefined &&
        lastFault?.inserts.some((insert) => insert.held)
      ) {
        heldBeforeKill = lastFault;
        await expect
          .poll(async () => (await definitions(seeded.askId))[0]?.finished_at, {
            message: "(g) A stored the model's definition before it was killed",
            timeout: 25_000,
          })
          .toEqual(expect.any(String));
        const committedBeforeKill = await definitions(seeded.askId);
        const firstSend = (await pageEvidence(page)).sends.find(
          (send) => send.method === "POST" && send.path === DEFINITIONS_PATH
        );
        const routed = await routedRequests("POST", DEFINITIONS_PATH);
        expect(
          committedBeforeKill,
          "(g) A committed the definition before it was killed"
        ).toHaveLength(1);
        if (firstSend?.key === undefined) throw new Error("(g) A's Define send had no key");
        expect(
          firstSend.status,
          "(g) A has not answered the send that committed the definition"
        ).toBeUndefined();
        expect(routed.length, "(g) the proxy forwarded the Define").toBeGreaterThan(0);
        expect(
          routed.every((request) => request.upstream === "a"),
          "(g) the committing process is A"
        ).toBe(true);
        timeline.add("before-kill", {
          committed: committedBeforeKill,
          fault: heldBeforeKill,
          routed,
        });
        const committed = committedBeforeKill[0];
        if (typeof committed?.person !== "string" || typeof committed.id !== "string") {
          throw new Error("(g) the committed definition did not name its person and id");
        }
        liveAtKill = await liveProcesses();
        await killProcess("a");
        killedAt = Date.now();
        killedAtDatabase = await sql("select now()");
        timeline.add("process-killed", { process: "a", signal: "SIGKILL" }, killedAt);
        await fault?.releaseAnswer?.();
        await lapseDefinitionLease(committed.person, firstSend.key, committed.id, timeline);
      }
      const now = await clock.now();
      const watchUntil = Math.min(
        pressedAt + WATCH_MS,
        answered === undefined ? Infinity : answered.at + AFTER_ANSWER_MS
      );
      if (answered !== undefined && now < watchUntil) {
        await clock.runFor(watchUntil - now);
        continue;
      }
      const holding = lastFault?.inserts.some((insert) => insert.held) ?? false;
      const waitingForTransaction =
        (letter === "e" || letter === "h") &&
        lastFault?.inserts[0]?.endedNoLaterThan === undefined;
      if (now >= watchUntil && !holding && !waitingForTransaction) {
        attached.observedUntil = now - pressedAt;
        timeline.page("observation-ended", { watchUntil: watchUntil - pressedAt }, now);
        break;
      }
      if (Date.now() >= pressedReal + RELEASE_BY_MS)
        throw new Error(`the trigger did not release within ${RELEASE_BY_MS / 1000} seconds`);
      await delay(POLL_MS);
    }
    if (answerSeen !== undefined) {
      attached.answerAfterRealMs = answerSeen - pressedReal;
      testInfo.annotations.push({
        description: String(answerSeen - pressedReal),
        type: "define-answer-after-real-ms",
      });
    }
    ui = await pageEvidence(page, true);
    calls = await defineCalls();
    const beforeCount = fault === undefined ? undefined : await fault.record();
    const rows = await definitions(seeded.askId);
    attached.definitions = rows;
    timeline.add("definitions-after-release", rows);
    const first = lastFault?.inserts[0];
    const keys = new Set(
      ui.sends.flatMap((send) =>
        send.method === "POST" && send.path === DEFINITIONS_PATH && send.key !== undefined
          ? [send.key]
          : []
      )
    );

    const holdMs = HOLD_MS[letter];
    if (HOLDS[letter] === "model" && holdMs !== undefined) {
      expect(calls.length, `(${letter}) the stand-in received a Define`).toBeGreaterThan(0);
      for (const call of calls) {
        expect(call.answeredAt, `(${letter}) the stand-in actually answered`).toEqual(
          expect.any(Number)
        );
        expect(
          call.receivedAt,
          `(${letter}) its call came before the row saw the stand-in hold it`
        ).toBeLessThanOrEqual(drive.heldSeen?.real ?? -Infinity);
        expect(
          call.releasedAt ?? 0,
          `(${letter}) the stand-in held its answer until the row let it go`
        ).toBeGreaterThanOrEqual(drive.released?.real ?? Infinity);
        expect(
          (drive.released?.page ?? 0) - (drive.heldSeen?.page ?? Infinity),
          `(${letter}) its answer came at least ${holdMs / 1_000} seconds after its call, on the page's clock`
        ).toBeGreaterThanOrEqual(holdMs);
        expect(call.status).toBe(200);
      }
    }
    if (letter === "b" || letter === "c") {
      expect(calls.length, `(${letter}) the stand-in received a Define`).toBeGreaterThan(0);
      for (const call of calls) {
        expect(call.answeredAt, `(${letter}) every call was answered`).toEqual(expect.any(Number));
        expect(call.status, `(${letter}) every answer refused the call`).toBe(
          letter === "b" ? 429 : 500
        );
      }
    }
    if (fault !== undefined) {
      expect(lastFault?.attempts, "the trigger saw an insert/update").toBeGreaterThan(0);
      expect(
        lastFault?.attempts,
        "every trigger attempt fits its durable record"
      ).toBeLessThanOrEqual(RECORD_SLOTS);
      expect(lastFault?.inserts).toHaveLength(lastFault?.attempts ?? 0);
    }
    if (letter === "d") {
      expect(first?.leftAt, "(d) the trigger let the insert go").toEqual(expect.any(Number));
      expect(
        first?.enteredAt ?? Infinity,
        "(d) the insert entered the trigger before the row saw it held"
      ).toBeLessThanOrEqual(drive.heldSeen?.real ?? -Infinity);
      expect(
        first?.leftAt ?? 0,
        "(d) the trigger held the insert until the row let it go"
      ).toBeGreaterThanOrEqual(drive.released?.real ?? Infinity);
      expect(
        (drive.released?.page ?? 0) - (drive.heldSeen?.page ?? Infinity),
        "(d) the trigger held the insert for 45 seconds, on the page's clock"
      ).toBeGreaterThanOrEqual(45_000);
    }
    if (letter === "e" || letter === "h") {
      expect(first, `(${letter}) the trigger held the first insert`).toBeDefined();
      expect(
        first?.endedAt,
        `(${letter}) Dispatch ended the held statement, or it finished sleeping`
      ).toEqual(expect.any(Number));
      if (letter === "e") {
        expect(
          first?.endedAt ?? 0,
          "(e) the insert stayed held until the popover answered"
        ).toBeGreaterThanOrEqual(answerSeen ?? Infinity);
        expect(heldAfterAnswer, "(e) the insert was still held after the popover answered").toBe(
          true
        );
      }
      if (first !== undefined && first.leftAt !== null) {
        expect(
          first.leftAt - first.enteredAt,
          `(${letter}) the trigger completed its 200-second sleep`
        ).toBeGreaterThanOrEqual(200_000);
      } else {
        expect(
          ["cancelled", "ended"],
          `(${letter}) Dispatch, not the fixture, cancelled or ended the statement`
        ).toContain(first?.endedBy);
      }
      if (usesHeldDefineTestBound) {
        expect(
          first?.leftAt,
          `(${letter}) Dispatch ended the insert before the fixture woke`
        ).toBeNull();
        // The real keypress precedes the POST, so this interval includes the entire request.
        const endAfterPress = (first?.endedNoLaterThan ?? Infinity) - pressedReal;
        attached.heldInsertEndAfterPressMs = endAfterPress;
        expect(
          endAfterPress,
          `(${letter}) Dispatch ended the held insert within 3 seconds of its 10-second test bound`
        ).toBeLessThanOrEqual(HELD_DEFINE_TEST_BOUND_MS + HELD_DEFINE_END_TOLERANCE_MS);
        expect(rows, `(${letter}) the ended insert left no definition to recover`).toHaveLength(
          0
        );
      }
      expect(
        beforeCount?.inserts.some((insert) => insert.held),
        "the trigger has released before rows are counted"
      ).toBe(false);
    }
    if (letter === "f" || letter === "i") {
      expect(
        lastFault?.inserts.every((insert) => insert.refusedAt !== null && insert.leftAt === null),
        `(${letter}) the trigger refused every insert`
      ).toBe(true);
    }
    if (letter === "f") {
      expect(
        ui.sends.some((send) => (send.status ?? 0) >= 500),
        "(f) Dispatch answered a 5xx"
      ).toBe(true);
    }
    if (letter === "i") {
      const firstSend = ui.sends.find(
        (send) => send.method === "POST" && send.path === DEFINITIONS_PATH && send.key !== undefined
      );
      expect(firstSend, "(i) the page sent the Define under a key").toBeDefined();
      const sends = ui.sends.filter((send) => send.key === firstSend?.key);
      expect(
        (firstSend?.answeredAt ?? Infinity) - (firstSend?.at ?? 0),
        `(i) the page's first send got no answer within its ${KEYED_SEND_ATTEMPT_MS / 1_000}-second try`
      ).toBeGreaterThan(KEYED_SEND_ATTEMPT_MS);
      expect(sends.length, "(i) so the page sent again under the same key").toBeGreaterThanOrEqual(
        2
      );
    }
    if (letter === "g") {
      expect(killedAt, "(g) the committing process stopped while its answer was held").toEqual(
        expect.any(Number)
      );
      expect(lastFault?.inserts[0]?.leftAt, "(g) the answer update never finished").toBeNull();
      expect(ui.sends[0]?.status ?? 0, "(g) the original send got no successful answer").not.toBe(
        201
      );
      const routed = await routedRequests("POST", DEFINITIONS_PATH);
      timeline.add("proxy-requests", routed);
      expect(
        routed.some((request) => request.upstream === "b"),
        "(g) B took a later send on the same database"
      ).toBe(true);
    }
    if (letter === "h") {
      expect(ui.presses, "(h) Define was pressed twice").toHaveLength(2);
      const secondAt = ui.presses[1] ?? 0;
      expect(
        Math.floor((secondAt - pressedAt) / 1_000),
        "(h) the second press came 35 seconds after the first"
      ).toBe(35);
      expect(
        first?.enteredAt ?? Infinity,
        "(h) the first insert entered the trigger before the second press"
      ).toBeLessThan(drive.secondPress?.before ?? -Infinity);
      expect(
        drive.heldAtSecondPress?.inserts[0]?.held,
        "(h) the trigger still held the first insert after the second press"
      ).toBe(true);
      expect(
        (first?.endedAt ?? 0) > (drive.secondPress?.after ?? Infinity),
        "(h) the first insert stayed held past the second press"
      ).toBe(true);
    }

    expect(
      ui.sends[0]?.at ?? -Infinity,
      "the Define went out after the browser's keydown"
    ).toBeGreaterThanOrEqual(pressedAt);
    expect(answered, `(${letter}) the popover showed a definition or failure`).toBeDefined();
    expect(
      (answered?.at ?? Infinity) - pressedAt,
      "the popover answered within 150 seconds of the first press"
    ).toBeLessThanOrEqual(BOUND_MS);
    const beforeAnswer = ui.ui.filter(
      (snapshot) => snapshot.at >= pressedAt && snapshot.at < (answered?.at ?? Infinity)
    );
    const firstShown = beforeAnswer.findIndex((snapshot) => snapshot.popover !== null);
    expect(firstShown, "the popover was shown while Define was out").toBeGreaterThanOrEqual(0);
    expect(
      beforeAnswer.slice(Math.max(0, firstShown)).every((snapshot) => snapshot.popover?.defining),
      "until the answer the popover visibly says the words are being defined"
    ).toBe(true);
    expect(
      ui.ui.filter((snapshot) => snapshot.at >= pressedAt).flatMap((snapshot) => snapshot.pending),
      "no card says Dispatch has not confirmed the Define, or counts two changes"
    ).toEqual([]);
    expect(keys.size, "the Define was sent under one key only").toBe(1);
    const endedAt = Math.min(answered?.at ?? Infinity, pressedAt + BOUND_MS);
    expect(
      ui.sends.filter((send) => send.at > endedAt && send.key !== undefined && keys.has(send.key)),
      "the page sends nothing under the Define key after its answer or 150 seconds"
    ).toEqual([]);
    const success = ["a", "d", "g"].includes(letter);
    expect(answered?.popover?.answer).toBe(success ? "definition" : "failure");
    if (success) {
      expect(answered?.popover?.paragraphs).toContain(MEANING);
      expect(rows).toHaveLength(1);
    } else if (letter === "f" || letter === "i") {
      expect(rows).toHaveLength(0);
      const refusal = ui.sends.find((send) => (send.status ?? 0) >= 500)?.answer;
      expect(refusal, "Dispatch's 5xx carried its refusal").toBeDefined();
      const body = JSON.parse(refusal ?? "null") as { error?: string; message?: string } | null;
      const reason = body?.error ?? body?.message;
      expect(reason, "the Dispatch refusal names a reason").toEqual(expect.any(String));
      expect(reason?.length).toBeGreaterThan(0);
      expect(answered?.popover?.reason, "the reason is visible text, not a tooltip").toBe(reason);
    } else {
      expect(rows.length).toBeLessThanOrEqual(1);
      if (letter === "b" || letter === "c") {
        expect(answered?.popover?.reason, "the visible reason names the model's refusal").toBe(
          `the model gave no definition: the model's provider answered ${letter === "b" ? "429 Too Many Requests" : "500 Internal Server Error"}`
        );
      } else {
        const reason = answered?.popover?.reason;
        expect(reason).toMatch(/^Dispatch did not answer within \d+ seconds$/);
        expect(
          Number(reason?.match(/\d+/)?.[0]),
          "the reason names a bound no longer than 150 seconds"
        ).toBeLessThanOrEqual(150);
      }
    }
    if (["e", "f", "h", "i"].includes(letter)) {
      expect(calls, "the stand-in received no Define before a successful insert").toHaveLength(0);
    } else if (!["b", "c"].includes(letter)) {
      expect(calls, "the stand-in received one Define call").toHaveLength(1);
    }
  } finally {
    try {
      ui = await pageEvidence(page, true);
      calls = await defineCalls();
      if (fault !== undefined) lastFault = await fault.record();
    } finally {
      for (const at of ui.presses) timeline.page("press", { words: WORDS }, at);
      for (const snapshot of ui.ui) timeline.page("page", snapshot, snapshot.at);
      for (const send of ui.sends) {
        timeline.page("request", send, send.at);
        if (send.answeredAt !== undefined) timeline.page("response", send, send.answeredAt);
        if (send.failedAt !== undefined) timeline.page("request-failed", send, send.failedAt);
      }
      for (const [index, call] of calls.entries()) {
        timeline.add("model-call", { ...call, n: index + 1 }, call.receivedAt);
        if (call.answeredAt !== undefined) {
          timeline.add(
            "model-answer",
            { answer: call.answer, n: index + 1, status: call.status },
            call.answeredAt
          );
        }
      }
      for (const insert of lastFault?.inserts ?? []) {
        timeline.add("trigger-entered", { n: insert.n, pid: insert.pid }, insert.enteredAt);
        if (insert.leftAt !== null) {
          timeline.add("trigger-completed-sleep", { n: insert.n }, insert.leftAt);
        }
        if (insert.cancelledAt !== null) {
          timeline.add("trigger-statement-cancelled", { n: insert.n }, insert.cancelledAt);
        }
        if (insert.refusedAt !== null) {
          timeline.add("trigger-refused-insert", { n: insert.n }, insert.refusedAt);
        }
      }
      attached.askId = seeded.askId;
      const firstAnswer = ui.ui.find(
        (snapshot) => snapshot.popover !== null && snapshot.popover.answer !== null
      );
      attached.outcome = {
        answeredAt: timeline.since(firstAnswer?.at),
        answer: firstAnswer?.popover?.answer ?? null,
        reason: firstAnswer?.popover?.reason ?? null,
      };
      attached.calls = calls.map((call) => ({
        ...call,
        receivedT: timeline.sinceReal(call.receivedAt),
        answeredT: timeline.sinceReal(call.answeredAt),
      }));
      attached.drive = drive;
      attached.trigger = lastFault;
      attached.sends = ui.sends;
      attached.timeline = timeline.json();
      const timelinePath = testInfo.outputPath("define-timeline.json");
      const resultPath = testInfo.outputPath("define-result.png");
      try {
        try {
          await page.screenshot({ caret: "initial", path: resultPath });
          await testInfo.attach("define-result", { contentType: "image/png", path: resultPath });
        } finally {
          await writeFile(timelinePath, `${JSON.stringify(attached, null, 2)}\n`);
          await testInfo.attach("define-timeline", {
            contentType: "application/json",
            path: timelinePath,
          });
        }
      } finally {
        try {
          await alice.close();
        } finally {
          try {
            await fault?.remove();
          } finally {
            if (killedAtDatabase !== undefined) {
              await forgetKilledProcess(liveAtKill, killedAtDatabase);
            }
          }
        }
      }
    }
  }
}
