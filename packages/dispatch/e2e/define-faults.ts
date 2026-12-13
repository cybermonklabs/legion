/** Real-stack Define faults and their evidence, shared by the one-process and lost-answer rows.
 *  Sequence writes survive a refused insert or a killed transaction, unlike an audit table.
 *
 *  The page runs on its installed clock (`page.clock`, `PageClock`), which goes at real speed until
 *  the row moves it, so the page's own bounds - its try on one send (`KEYED_SEND_ATTEMPT_MS`), its
 *  deadline for a write's answer, its bound on a Define - fall due when the row moves the page's
 *  clock past them, not after that much real time. A fault the row ends - a stand-in that holds its
 *  answer, a trigger that holds the insert - holds the Define until the row lets it go, once the
 *  page's clock has moved the case's seconds (`HOLD_MS`). The fault Dispatch ends, the insert (e)
 *  and (h) hold, ends at the server's own bound on a Define, which the harness shortens to 30 s
 *  (DISPATCH_TEST_DEFINE_BOUND; e2e/run-server.sh says why 30 s). What the page records - its
 *  keydowns, what it draws and what it sends - is on the page's clock; what the stand-in, Postgres
 *  and this process record is on the real one; each check compares times of one clock. */
import { writeFile } from "node:fs/promises";
import { setTimeout as delay } from "node:timers/promises";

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
import { killProcess, restoreProcesses } from "./process-control";
import { sql } from "./psql";
import type { ProxiedRequest } from "./round-robin-proxy";
import { sqlLiteral } from "./seed";
import { type Browser, expect, type Locator, type Page, type TestInfo } from "./test";
import { asUser } from "./users";

const WORDS = "audit";
const MEANING = "The check that compares each ledger row with its mirror before the ledger moves.";
const DEFINING = `Defining “${WORDS}”…`;
const FAILED = "Dispatch could not define these words.";
const DEFINITIONS_PATH = "/api/v1/definitions";
/** The 150 seconds a Define ends in, on the page's clock. */
const BOUND_MS = 150_000;
/** How long the row watches a Define the page never answers, on the page's clock. */
const WATCH_MS = 210_000;
/** How long after the first press, on the real clock, the trigger may still hold a statement
 *  before the row fails. */
const RELEASE_BY_MS = WATCH_MS + 60_000;
/** Each Define row's own limit: a minute past `RELEASE_BY_MS`. */
export const DEFINE_ROW_TIMEOUT_MS = RELEASE_BY_MS + 60_000;
/** How long the row watches the page's sends after its answer, on the page's clock: every retry
 *  wait the page arms falls due inside it. */
const AFTER_ANSWER_MS = 30_000;
const AGAIN_MS = 35_000;
/** How far the row moves the page's clock past a time it aims past, or stops short of one it
 *  must stay before: a timer the page armed a moment after a send falls due inside it. */
const PAST_MS = 1_000;
/** How long the row waits on the real clock for what the stack does at once: a Define call
 *  reaching the stand-in, an insert reaching the trigger, the page's repeat being answered. */
const EVENT_MS = 15_000;
const POLL_MS = 250;
const SCHEMA = "define_fault";
// Even a broken page retrying once a second fits the entire 210-second observation.
const RECORD_SLOTS = 256;
const NOW_MS = "floor(extract(epoch from clock_timestamp()) * 1000)::bigint";

type Fields = Record<string, unknown>;
export type DefineCase = "a" | "b" | "c" | "d" | "e" | "f" | "g" | "h" | "i";

/** What holds a case's Define: the stand-in's answer or the trigger's insert, each held until the
 *  row lets it go, or the trigger's 200-second sleep, which Dispatch ends at its own bound. (g)'s
 *  hold is its own (`checkDefineEnds`), and the other cases hold nothing. */
type Hold = "model" | "insert" | "sleep";
const HOLDS: Partial<Record<DefineCase, Hold>> = {
  a: "model",
  d: "insert",
  e: "sleep",
  h: "sleep",
  i: "model",
};

/** How long, on the page's clock, a hold the row ends keeps the Define before the row lets it go:
 *  the stand-in's answer where the fault is a slow model ((i)'s outlasts the page's try on one
 *  send, `KEYED_SEND_ATTEMPT_MS`, by 5 seconds), and the trigger's hold of the insert in (d). */
const HOLD_MS: Partial<Record<DefineCase, number>> = {
  a: 40_000,
  d: 45_000,
  i: KEYED_SEND_ATTEMPT_MS + 5_000,
};

interface Entry {
  readonly at: number;
  /** Which clock `at` was read on. */
  readonly clock: "page" | "real";
  readonly kind: string;
  readonly detail: unknown;
}

/** The page's installed clock (`page.clock.install()`), which goes at real speed except where the
 *  row moves it. How far it stands from the real clock is read before the first move and after
 *  each, so a time read on the real clock - this process's, the stand-in's or Postgres's - can be
 *  placed on the page's for the timeline; no check compares times of two clocks. */
class PageClock {
  /** Each reading of the page's clock less the real one, at the real time it was read. */
  private readonly offsets: { readonly at: number; readonly offset: number }[] = [];

  constructor(private readonly page: Page) {}

  /** The time on the page's clock now. */
  now(): Promise<number> {
    return this.page.evaluate(() => Date.now());
  }

  /** Reads how far the page's clock stands from the real one: before the row moves it, and again
   *  after each move. */
  async calibrate(): Promise<void> {
    const before = Date.now();
    const page = await this.now();
    const after = Date.now();
    this.offsets.push({ at: after, offset: page - (before + after) / 2 });
  }

  /** Moves the page's clock forward to `to`, firing once, at `to`, every page timer due by then,
   *  as a laptop's lid closed for that long would. A clock already past `to` stays where it is. */
  async jumpTo(to: number): Promise<void> {
    // One reading of the page's clock is the measure of the move itself, so no settled state
    // applies: the clock goes on at real speed, which only lands the move a moment later.
    const from = await this.now();
    if (to <= from) return;
    await this.page.clock.fastForward(to - from);
    await this.calibrate();
  }

  /** Runs the page's clock `ms` forward, firing each timer due in that span at its own time, the
   *  timers those timers arm included. */
  async runFor(ms: number): Promise<void> {
    await this.page.clock.runFor(ms);
    await this.calibrate();
  }

  /** Moves the page's clock forward to `to` as `jumpTo` does, and holds it there: from here only a
   *  `runFor` or a `resume` spends page time. */
  async pauseAt(to: number): Promise<void> {
    await this.page.clock.pauseAt(to);
    await this.calibrate();
  }

  /** Lets a held clock go on at real speed again. */
  async resume(): Promise<void> {
    await this.page.clock.resume();
    await this.calibrate();
  }

  /** `at` on the real clock, placed on the page's by the last reading of the two before it. */
  toPage(at: number): number {
    const before = this.offsets.filter((reading) => reading.at <= at);
    return at + ((before.at(-1) ?? this.offsets[0])?.offset ?? 0);
  }
}

/** The reproduction's timeline on the page's clock, serialized relative to the actual first
 *  keydown; an entry read on the real clock is placed on the page's (`PageClock.toPage`). */
class Timeline {
  readonly entries: Entry[] = [];
  /** The first keydown, on the page's clock. */
  pressedAt: number | undefined;

  constructor(private readonly clock: PageClock) {}

  /** An entry at `at` on the real clock, now by default. */
  add(kind: string, detail: unknown, at = Date.now()): void {
    this.entries.push({ at, clock: "real", detail, kind });
  }

  /** An entry at `at` on the page's clock. */
  page(kind: string, detail: unknown, at: number): void {
    this.entries.push({ at, clock: "page", detail, kind });
  }

  /** Milliseconds from the first keydown to `at` on the page's clock, or null where either is
   *  unknown. */
  since(at: number | undefined): number | null {
    return at === undefined || this.pressedAt === undefined ? null : at - this.pressedAt;
  }

  /** Milliseconds from the first keydown to `at` on the real clock, placed on the page's. */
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
  /** Every send under a Define key, a read included, and the actual answer to each. */
  readonly sends: Send[];
}

/** Records in the browser, on the page's clock: mutations, not just the states a 250 ms Node poll
 *  happens to see, and every `fetch` to the definitions route or under a Define's key at the
 *  moment the page makes it, with its answer or its failure. */
async function watchPage(page: Page): Promise<void> {
  await page.evaluate(
    ({ defining, definitionsPath, failed, meaning }) => {
      const evidence: BrowserEvidence = { presses: [], sends: [], ui: [] };
      // The reads of answers' bodies still running, which a settled read waits for.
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
      // The page's client calls the global `fetch` at each request, so a wrapper put in place now
      // sees every send of the Define, each at the moment the page makes it.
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
          // This reaction is the answer's first, so the body is copied before the page reads it.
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

/** A copy of the page's record so far; `settled`, once each answer body it is reading is read.
 *  A row that failed before `watchPage` ran reads an empty record. */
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
  readonly held: boolean;
  readonly action: "hold" | "refuse";
  endedAt?: number;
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
  /** Lets go the insert the trigger holds until the row says so: (d)'s. */
  readonly releaseHold?: () => Promise<void>;
}

/** Preallocates sequence slots so every insert's times survive a rollback, not just the last one's.
 *  The slot bound is asserted, so overflowing it cannot turn missing evidence into a pass.
 *  Only the fixture trigger runs as its owner with a fixed search path to access its private
 *  recorder sequences; caller writes remain on dispatch_app. */
async function installTrigger(
  letter: DefineCase,
  askId: string,
  timeline: Timeline
): Promise<Fault> {
  const table = letter === "g" ? "request_keys" : "definitions";
  const action = letter === "f" || letter === "i" ? "refuse" : "hold";
  // A refused insert sleeps for no time, and (d)'s sleeps until the row lets it go (`releaseHold`),
  // checking every 50 ms; the others sleep 200 seconds, or until Dispatch ends the statement.
  const seconds = action === "hold" && letter !== "d" ? 200 : null;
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
      end loop;
    end $$`,
    `create function ${SCHEMA}.fault() returns trigger
      language plpgsql security definer set search_path = pg_catalog, public as $$
      declare n bigint;
      begin
        if ${condition} then
          n := nextval('${SCHEMA}.attempts');
          perform setval(format('${SCHEMA}.entered_%s', n)::regclass, ${NOW_MS});
          perform setval(format('${SCHEMA}.pid_%s', n)::regclass, pg_backend_pid());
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
  // A statement Dispatch ends can leave no sequence record: a second interrupt can land in the
  // handler before its setval, or the connection can close. Such an end shows only in the reads:
  // an insert seen sleeping, then not sleeping with no record of how it stopped. Its last read
  // while sleeping is the lower bound of its end, and a later read that sees it sleeping again
  // withdraws that end. Once the fixture starts ending backends itself, a newly stopped sleep is
  // no longer evidence that Dispatch ended it.
  const lastHeldAt = new Map<number, number>();
  const polledEndAt = new Map<number, number>();
  let fixtureEndsSleepers = false;
  const record = async (): Promise<TriggerRecord> => {
    const read = JSON.parse(
      await sql(`select json_build_object(
      'at', ${NOW_MS},
      'attempts', (select case when is_called then last_value else 0 end from ${SCHEMA}.attempts),
      'inserts', coalesce((select json_agg(json_build_object(
        'n', n, 'enteredAt', e.last_value, 'leftAt', l.last_value, 'pid', p.last_value,
        'cancelledAt', c.last_value, 'refusedAt', r.last_value,
        'held', coalesce(a.wait_event = 'PgSleep', false), 'action', '${action}') order by n)
        from generate_series(1, ${RECORD_SLOTS}) n
        join pg_sequences e on e.schemaname = '${SCHEMA}' and e.sequencename = 'entered_' || n
        join pg_sequences l on l.schemaname = '${SCHEMA}' and l.sequencename = 'left_' || n
        join pg_sequences c on c.schemaname = '${SCHEMA}' and c.sequencename = 'cancelled_' || n
        join pg_sequences r on r.schemaname = '${SCHEMA}' and r.sequencename = 'refused_' || n
        join pg_sequences p on p.schemaname = '${SCHEMA}' and p.sequencename = 'pid_' || n
        left join pg_stat_activity a on a.pid = p.last_value and a.state = 'active'
        where e.last_value is not null), '[]'::json))`)
    ) as TriggerRecord;
    for (const insert of read.inserts) {
      const heldAt = lastHeldAt.get(insert.n);
      if (insert.held) {
        lastHeldAt.set(insert.n, read.at);
        polledEndAt.delete(insert.n);
      } else if (
        heldAt !== undefined &&
        !fixtureEndsSleepers &&
        insert.leftAt === null &&
        insert.cancelledAt === null &&
        insert.refusedAt === null
      ) {
        polledEndAt.set(insert.n, heldAt);
      }
      const polled = polledEndAt.get(insert.n);
      insert.endedAt = insert.leftAt ?? insert.cancelledAt ?? polled;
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
    // The read above is the last one before the fixture may end a sleep itself.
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
      action === "hold" && seconds === null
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

function rulesFor(letter: DefineCase, link: string): FakeModelRule[] {
  if (letter === "b" || letter === "c") {
    return [
      { reply: { status: letter === "b" ? 429 : 500, text: "the model refuses this definition" } },
    ];
  }
  const rule = defineRule(WORDS, MEANING, [link]);
  return [HOLDS[letter] === "model" ? { ...rule, reply: { ...rule.reply, held: true } } : rule];
}

/** The stand-in model's calls that carry the Define prompt. */
async function defineCalls(): Promise<FakeModelRequest[]> {
  return (await modelRequests()).filter((call) => call.text.includes(DEFINE_PROMPT));
}

/** The Define posts the round-robin proxy forwarded, each with the process it went to. */
async function routedDefines(): Promise<ProxiedRequest[]> {
  const response = await fetch(`${baseUrl}/_proxy/requests`);
  expect(response.ok).toBe(true);
  return ((await response.json()) as ProxiedRequest[]).filter(
    (request) => request.method === "POST" && request.path === DEFINITIONS_PATH
  );
}

/** Deletes the registry rows of the process (g) SIGKILLed, then starts A again, so the stack goes
 *  to the next row with the two registered live processes it had. A killed process runs no
 *  deregister (`processes.Registration.Deregister`), so its row would stay until the prune loop's
 *  ten-minute age (`processes.PruneAge`) beside the A the next reset starts, and a later row that
 *  counts the registry (schema-switch.multiprocess.e2e.ts) would read three rows. Of the processes
 *  live at the kill, the killed one is the one whose heartbeat stops: the other stamps its row
 *  again within one `processes.HeartbeatInterval` (5 s), the killed one never does. The delete is
 *  `processes.deregisterStatement`'s, the rows a process deletes when it stops itself. */
async function forgetKilledProcess(liveAtKill: readonly string[], killedAt: string): Promise<void> {
  const candidates = liveAtKill.map(sqlLiteral).join(", ");
  let beating: string[] = [];
  await expect
    .poll(
      async () => {
        beating = (
          await sql(
            `select instance from server_processes where instance in (${candidates}) and heartbeat_at > ${sqlLiteral(killedAt)}::timestamptz`
          )
        )
          .split("\n")
          .filter((row) => row !== "");
        return beating.length;
      },
      {
        message: "(g) every process live at the kill but A stamped its heartbeat after it",
        timeout: 30_000,
      }
    )
    .toBe(liveAtKill.length - 1);
  const killed = liveAtKill.filter((instance) => !beating.includes(instance));
  expect(killed, "(g) one registered process stopped its heartbeat at the kill").toHaveLength(1);
  await sql(`with removed as (
      delete from server_processes where instance = ${sqlLiteral(killed[0] ?? "")}::uuid
      returning instance
    ), keywords as (
      delete from server_process_keyword_spec_vectors k using removed where k.instance = removed.instance
    )
    delete from server_process_excerpts_owed_by_document e using removed where e.instance = removed.instance`);
  await restoreProcesses();
}

/** What the row did to a held Define, each on the clock a check reads it on. */
interface Drive {
  /** When the row first saw the fault hold the Define, on both clocks. */
  heldSeen?: { readonly page: number; readonly real: number };
  /** When the row let go a hold it ends - the stand-in's answer, or the trigger's insert - on both
   *  clocks, read just before it did. */
  released?: { readonly page: number; readonly real: number };
  /** The real clock just before and just after (h)'s second keydown. */
  secondPress?: { readonly before: number; readonly after: number };
  /** The trigger's record read just after (h)'s second keydown. */
  heldAtSecondPress?: TriggerRecord;
}

/** Takes a held Define through the page's own bounds on the page's clock (`PageClock`): past its
 *  try on the first send, so the page sends again under the key while Dispatch still holds the
 *  Define; for (h), to the second press 35 seconds after the first; then to the case's seconds
 *  (`HOLD_MS`), where the row lets the hold go, or, where Dispatch ends the hold, to just inside
 *  the 150 seconds the page must answer in. Each step waits for its event, never for a time. A
 *  case that holds nothing is left to the page's own pace, and `drive` keeps what each step did. */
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
  // The page's record is append-only, and a held Define is one whose first send went out, so
  // this one read already holds that send.
  const firstSent = (await pageEvidence(page)).sends[0]?.at ?? pressedAt;
  await clock.jumpTo(firstSent + KEYED_SEND_ATTEMPT_MS + PAST_MS);
  // The wait before the page's first retry runs now on the page's clock, where the page armed it as
  // it gave its first send up, and otherwise at the page's own pace: either way it sends again.
  await clock.runFor(FIRST_BACKOFF_MS);
  await expect
    .poll(
      async () =>
        (await pageEvidence(page)).sends.filter(
          (send) => send.method === "POST" && send.path === DEFINITIONS_PATH
        )[1]?.status ?? null,
      {
        message: `(${letter}) past its try on one send the page sent the held Define again, and Dispatch answered`,
        timeout: EVENT_MS,
      }
    )
    .not.toBeNull();
  if (letter === "h") {
    // The page's clock stands still from a second before the second press to the press itself,
    // so the press lands 35 seconds after the first on the page's clock however long the
    // selection takes; a timer the selection arms in that second runs as the clock moves.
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
    // Dispatch ends this hold, so the page answers by its own bound: inside the 150 seconds.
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

/** Runs the same measurement and assertions for both harness modes.
 *  Assertions about outcomes follow assertions that the case's fault really happened. */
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
  // The processes live at the kill and the database's now() just after it, for the cleanup.
  let liveAtKill: string[] = [];
  let killedAtDatabase: string | undefined;
  let heldBeforeKill: TriggerRecord | undefined;
  try {
    if (letter === "g") {
      await alice.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
    }
    // Before the page loads, so every timer it arms runs on the clock the row moves.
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
    // The page's record is append-only, filled by its MutationObserver, keydown listener and
    // fetch wrapper, so each read is a copy of the complete log so far.
    ui = await pageEvidence(page);
    timeline.pressedAt = ui.presses[0];
    if (timeline.pressedAt === undefined) throw new Error("the page recorded no Define keydown");
    const pressedAt = timeline.pressedAt;
    await driveFault(letter, page, clock, hand.question, fault, pressedAt, timeline, drive);
    let answered: UiSnapshot | undefined;
    // The real clock just after the read of the page's record that first held the answer.
    let answerSeen: number | undefined;
    let lastFaultJson = "";
    for (;;) {
      // The page's record is append-only, filled by its MutationObserver, keydown listener and
      // fetch wrapper, so each read is a copy of the complete log so far.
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
        const committedBeforeKill = await definitions(seeded.askId);
        const sent = ui.sends.filter(
          (send) => send.method === "POST" && send.path === DEFINITIONS_PATH
        );
        const routed = await routedDefines();
        // A committed row is visible from another connection while A still holds this send's answer.
        expect(
          committedBeforeKill,
          "(g) A committed the definition before it was killed"
        ).toHaveLength(1);
        expect(sent.length, "(g) a Define send reached A").toBeGreaterThan(0);
        expect(
          sent[0]?.status,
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
        // Live by the registry's own rule: a heartbeat within processes.LiveWindow (15 s).
        liveAtKill = (
          await sql(
            `select instance from server_processes where heartbeat_at > now() - interval '15 seconds' order by instance`
          )
        )
          .split("\n")
          .filter((row) => row !== "");
        await killProcess("a");
        killedAt = Date.now();
        killedAtDatabase = await sql("select now()");
        timeline.add("process-killed", { process: "a", signal: "SIGKILL" }, killedAt);
        await fault?.releaseAnswer?.();
      }
      // One reading of the page's clock is the observation's own measure: it says whether the
      // watch after the answer is still to run, has run, or the page never answered.
      const now = await clock.now();
      const watchUntil = Math.min(
        pressedAt + WATCH_MS,
        answered === undefined ? Infinity : answered.at + AFTER_ANSWER_MS
      );
      if (answered !== undefined && now < watchUntil) {
        // Every page timer that falls due in the watch runs now, each at its own time on the
        // page's clock, so a send one makes is in the page's record when the next read takes it.
        await clock.runFor(watchUntil - now);
        continue;
      }
      // Keep the page open until the trigger releases naturally: closing it would cancel the
      // statement and manufacture (e)'s fault evidence. Only (g) deliberately ends its backend.
      const holding = lastFault?.inserts.some((insert) => insert.held) ?? false;
      if (now >= watchUntil && !holding) {
        attached.observedUntil = now - pressedAt;
        timeline.page("observation-ended", { watchUntil: watchUntil - pressedAt }, now);
        break;
      }
      if (Date.now() >= pressedReal + RELEASE_BY_MS)
        throw new Error(`the trigger did not release within ${RELEASE_BY_MS / 1000} seconds`);
      // The 250 ms pause paces the reads of the page's record and, where the case has one, the
      // trigger's, while the page answers at its own pace or Dispatch still holds a statement:
      // each read is the observation itself, so there is no state to wait for instead.
      await delay(POLL_MS);
    }
    if (answerSeen !== undefined) {
      // The real time from the first keydown to the read that first held the answer: what (e) and
      // (h) need to stay under the server's own bound on a Define, which ends their insert
      // (DISPATCH_TEST_DEFINE_BOUND, e2e/run-server.sh). The report carries it as an annotation.
      attached.answerAfterRealMs = answerSeen - pressedReal;
      testInfo.annotations.push({
        description: String(answerSeen - pressedReal),
        type: "define-answer-after-real-ms",
      });
    }
    // Settled, so every answer body the page was reading is read before a check reads one.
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

    // Fault assertions come before all assertions about the popover or the retry policy.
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
      // (h)'s fault is its hold across the second press, checked below: a second press can start a
      // second write whose popover answers after the first insert's 200 seconds are over.
      if (letter === "e") {
        // Both on the real clock: the answer came before the read that first held it.
        expect(
          first?.endedAt ?? 0,
          "(e) the insert stayed held until the popover answered"
        ).toBeGreaterThanOrEqual(answerSeen ?? Infinity);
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
      const routed = await routedDefines();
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
      // On the real clock, as the trigger's own times are.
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
    if (!["b", "c"].includes(letter))
      expect(calls, "the stand-in received one Define call").toHaveLength(1);
  } finally {
    // Capture before closing: closing a page aborts requests and is not evidence of the retry bound.
    try {
      // The page's record is append-only, filled by its MutationObserver, keydown listener and
      // fetch wrapper, so each read is a copy of the complete log so far; settled, every answer
      // body it was reading is read.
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
          // The page as the person sees it once the observation ended, taken before it closes;
          // `caret: "initial"` keeps the screenshot from hiding the caret on the page.
          await page.screenshot({ caret: "initial", path: resultPath });
          await testInfo.attach("define-result", { contentType: "image/png", path: resultPath });
        } finally {
          // Written to the row's output and attached by path, so a passing run keeps it too.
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
