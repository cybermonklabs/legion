/** Real-stack Define faults and their evidence, shared by the one-process and lost-answer rows.
 *  Sequence writes survive a refused insert or a killed transaction, unlike an audit table. */
import { writeFile } from "node:fs/promises";
import { setTimeout as delay } from "node:timers/promises";

import { KEYED_SEND_ATTEMPT_MS } from "../web/src/features/writes/keyed-write";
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
import { modelRequests, setModelRules } from "./fake-model-helpers";
import { processPinCookie } from "./harness-processes";
import { killProcess, restoreProcesses } from "./process-control";
import { sql } from "./psql";
import type { ProxiedRequest } from "./round-robin-proxy";
import { sqlLiteral } from "./seed";
import { type Browser, expect, type Page, type Request, type TestInfo } from "./test";
import { asUser } from "./users";

const WORDS = "audit";
const MEANING = "The check that compares each ledger row with its mirror before the ledger moves.";
const DEFINING = `Defining “${WORDS}”…`;
const FAILED = "Dispatch could not define these words.";
const DEFINITIONS_PATH = "/api/v1/definitions";
const BOUND_MS = 150_000;
const WATCH_MS = 210_000;
/** How long after the first press the trigger may still hold a statement before the row fails. */
const RELEASE_BY_MS = WATCH_MS + 60_000;
/** Each Define row's own limit: a minute past `RELEASE_BY_MS`. */
export const DEFINE_ROW_TIMEOUT_MS = RELEASE_BY_MS + 60_000;
const AFTER_ANSWER_MS = 30_000;
const AGAIN_MS = 35_000;
const POLL_MS = 250;
const SCHEMA = "define_fault";
// Even a broken page retrying once a second fits the entire 210-second observation.
const RECORD_SLOTS = 256;
const NOW_MS = "floor(extract(epoch from clock_timestamp()) * 1000)::bigint";

type Fields = Record<string, unknown>;
export type DefineCase = "a" | "b" | "c" | "d" | "e" | "f" | "g" | "h" | "i";
/** How long the stand-in waits before it answers a Define, in the cases whose fault is a slow
 *  model: (i)'s outlasts the page's try on one send (`KEYED_SEND_ATTEMPT_MS`) by 5 seconds. */
const MODEL_DELAY_MS: Partial<Record<DefineCase, number>> = {
  a: 40_000,
  i: KEYED_SEND_ATTEMPT_MS + 5_000,
};

interface Entry {
  readonly at: number;
  readonly kind: string;
  readonly detail: unknown;
}

/** The reproduction's wall-clock timeline, serialized relative to the actual first keydown. */
class Timeline {
  readonly entries: Entry[] = [];
  pressedAt: number | undefined;

  add(kind: string, detail: unknown, at = Date.now()): void {
    this.entries.push({ at, detail, kind });
  }

  /** Milliseconds from the first keydown to `at`, or null where either is unknown. */
  since(at: number | undefined): number | null {
    return at === undefined || this.pressedAt === undefined ? null : at - this.pressedAt;
  }

  json(): unknown[] {
    return [...this.entries]
      .sort((a, b) => a.at - b.at)
      .map(({ at, detail, kind }) => ({ detail, kind, t: this.since(at) }));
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

/** Keeps every send under a Define key, including a read, and the actual answer to each. */
function watchNetwork(page: Page, timeline: Timeline) {
  const keys = new Set<string>();
  const sends: Send[] = [];
  const tracked = new Map<Request, Send>();
  const reading = new Set<Promise<void>>();
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    const key = request.headers()["idempotency-key"];
    if (path === DEFINITIONS_PATH && request.method() === "POST" && key !== undefined) {
      keys.add(key);
    }
    if (path !== DEFINITIONS_PATH && (key === undefined || !keys.has(key))) return;
    const send: Send = {
      at: Date.now(),
      body: request.postData(),
      key,
      method: request.method(),
      path,
    };
    sends.push(send);
    tracked.set(request, send);
    timeline.add("request", { ...send }, send.at);
  });
  page.on("response", (response) => {
    const send = tracked.get(response.request());
    if (send === undefined) return;
    send.answeredAt = Date.now();
    send.status = response.status();
    const read = response
      .text()
      .catch((error: unknown) => `body unreadable: ${String(error)}`)
      .then((body) => {
        send.answer = body;
        timeline.add("response", { ...send }, send.answeredAt);
      });
    reading.add(read);
    void read.finally(() => reading.delete(read));
  });
  page.on("requestfailed", (request) => {
    const send = tracked.get(request);
    if (send === undefined) return;
    send.failedAt = Date.now();
    send.failure = request.failure()?.errorText ?? "request failed";
    timeline.add("request-failed", { ...send }, send.failedAt);
  });
  return { keys, sends, settled: () => Promise.all(reading) };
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
}

/** Records mutations in the browser, not just the states a 250 ms Node poll happens to see. */
async function watchPage(page: Page): Promise<void> {
  await page.evaluate(
    ({ defining, failed, meaning }) => {
      const evidence: BrowserEvidence = { presses: [], ui: [] };
      Object.assign(window, { __defineEvidence: evidence });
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
    },
    { defining: DEFINING, failed: FAILED, meaning: MEANING }
  );
}

function pageEvidence(page: Page): Promise<BrowserEvidence> {
  return page.evaluate(
    () => (window as typeof window & { __defineEvidence: BrowserEvidence }).__defineEvidence
  );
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
  // A refused insert sleeps for no time, so only a held one has seconds.
  const seconds = action === "hold" ? (letter === "d" ? 45 : 200) : null;
  const condition =
    letter === "g"
      ? `old.status is null and new.status is not null and new.method = 'POST' and new.path = '${DEFINITIONS_PATH}'`
      : `new.ask_id::text = ${sqlLiteral(askId)}`;
  await sql(
    "begin",
    `create schema ${SCHEMA}`,
    `create sequence ${SCHEMA}.attempts`,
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
            perform pg_sleep(${seconds});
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
  timeline.add("trigger-installed", { action, seconds, table });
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
  const delayMs = MODEL_DELAY_MS[letter];
  return [{ ...rule, reply: { ...rule.reply, ...(delayMs === undefined ? {} : { delayMs }) } }];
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

/** Runs the same measurement and assertions for both harness modes.
 *  Assertions about outcomes follow assertions that the case's fault really happened. */
export async function checkDefineEnds(
  browser: Browser,
  testInfo: TestInfo,
  letter: DefineCase
): Promise<void> {
  const timeline = new Timeline();
  const attached: Fields = { case: letter, words: WORDS };
  await seedProject();
  const seeded = await seedSurface("inbox row");
  await setLiveSessions([TESTER]);
  const { link } = await definingBlockLink(seeded);
  await setModelRules(rulesFor(letter, link));
  const alice = await asUser(browser, "alice");
  let fault: Fault | undefined;
  let lastFault: TriggerRecord | undefined;
  let ui: BrowserEvidence = { presses: [], ui: [] };
  let calls: readonly FakeModelRequest[] = [];
  const page = await alice.newPage();
  const network = watchNetwork(page, timeline);
  let killedAt: number | undefined;
  // The processes live at the kill and the database's now() just after it, for the cleanup.
  let liveAtKill: string[] = [];
  let killedAtDatabase: string | undefined;
  let heldBeforeKill: TriggerRecord | undefined;
  let heldAtSecondPress: TriggerRecord | undefined;
  try {
    if (letter === "g") {
      await alice.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
    }
    const hand = await openSurface(page, "inbox row", seeded);
    await hand.grab();
    await selectWords(hand.question, WORDS);
    if (["d", "e", "f", "g", "h", "i"].includes(letter)) {
      fault = await installTrigger(letter, seeded.askId, timeline);
    }
    await watchPage(page);
    await page.keyboard.press("d");
    // The page's record is append-only, filled by its MutationObserver and keydown listener, so
    // each read is a copy of the complete log so far.
    ui = await pageEvidence(page);
    timeline.pressedAt = ui.presses[0];
    if (timeline.pressedAt === undefined) throw new Error("the page recorded no Define keydown");
    const pressedAt = timeline.pressedAt;
    let answered: UiSnapshot | undefined;
    let lastFaultJson = "";
    let again = false;
    for (;;) {
      if (letter === "h" && !again && Date.now() >= pressedAt + AGAIN_MS - 1_000) {
        await selectWords(hand.question, WORDS);
        // Selection is ready before the deadline; only the key press waits for 35 seconds.
        await delay(Math.max(0, pressedAt + AGAIN_MS - Date.now()));
        await page.keyboard.press("d");
        heldAtSecondPress = await fault?.record();
        timeline.add("trigger-at-second-press", heldAtSecondPress);
        again = true;
      }
      // The page's record is append-only, filled by its MutationObserver and keydown listener, so
      // each read is a copy of the complete log so far.
      ui = await pageEvidence(page);
      answered ??= ui.ui.find(
        (snapshot) =>
          snapshot.at >= pressedAt && snapshot.popover !== null && snapshot.popover.answer !== null
      );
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
        const sent = network.sends.filter(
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
      const now = Date.now();
      const watchUntil = Math.min(
        pressedAt + WATCH_MS,
        answered === undefined ? Infinity : answered.at + AFTER_ANSWER_MS
      );
      // Keep the page open until the trigger releases naturally: closing it would cancel the
      // statement and manufacture (e)'s fault evidence. Only (g) deliberately ends its backend.
      const holding = lastFault?.inserts.some((insert) => insert.held) ?? false;
      if (now >= watchUntil && !holding) {
        attached.observedUntil = now - pressedAt;
        timeline.add("observation-ended", { watchUntil: watchUntil - pressedAt }, now);
        break;
      }
      if (now >= pressedAt + RELEASE_BY_MS)
        throw new Error(`the trigger did not release within ${RELEASE_BY_MS / 1000} seconds`);
      // The 250 ms pause paces the reads of the page's record and, where the case has one, the
      // trigger's: each read is the observation itself, so there is no state to wait for instead.
      await delay(POLL_MS);
    }
    calls = await defineCalls();
    const beforeCount = fault === undefined ? undefined : await fault.record();
    const rows = await definitions(seeded.askId);
    attached.definitions = rows;
    timeline.add("definitions-after-release", rows);
    const first = lastFault?.inserts[0];

    // Fault assertions come before all assertions about the popover or the retry policy.
    const modelDelayMs = MODEL_DELAY_MS[letter];
    if (modelDelayMs !== undefined) {
      expect(calls.length, `(${letter}) the stand-in received a Define`).toBeGreaterThan(0);
      for (const call of calls) {
        expect(call.answeredAt, `(${letter}) the stand-in actually answered`).toEqual(
          expect.any(Number)
        );
        expect(
          (call.answeredAt ?? 0) - call.receivedAt,
          `(${letter}) its answer came at least ${modelDelayMs / 1_000} seconds after its call`
        ).toBeGreaterThanOrEqual(modelDelayMs);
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
        (first?.leftAt ?? 0) - (first?.enteredAt ?? Infinity),
        "(d) the trigger held the insert for 45 seconds"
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
        const answerAt = answered?.at ?? pressedAt + BOUND_MS;
        expect(
          first?.endedAt ?? 0,
          "(e) the insert stayed held until the popover answered"
        ).toBeGreaterThanOrEqual(answerAt);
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
        network.sends.some((send) => (send.status ?? 0) >= 500),
        "(f) Dispatch answered a 5xx"
      ).toBe(true);
    }
    if (letter === "i") {
      const firstSend = network.sends.find(
        (send) => send.method === "POST" && send.path === DEFINITIONS_PATH && send.key !== undefined
      );
      expect(firstSend, "(i) the page sent the Define under a key").toBeDefined();
      const sends = network.sends.filter((send) => send.key === firstSend?.key);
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
      expect(
        network.sends[0]?.status ?? 0,
        "(g) the original send got no successful answer"
      ).not.toBe(201);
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
      expect(
        first?.enteredAt ?? Infinity,
        "(h) the first insert entered the trigger before the second press"
      ).toBeLessThan(secondAt);
      expect(
        heldAtSecondPress?.inserts[0]?.held,
        "(h) the trigger still held the first insert after the second press"
      ).toBe(true);
      expect(
        (first?.endedAt ?? 0) > secondAt,
        "(h) the first insert stayed held past the second press"
      ).toBe(true);
    }

    expect(
      network.sends[0]?.at ?? -Infinity,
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
    expect(network.keys.size, "the Define was sent under one key only").toBe(1);
    const endedAt = Math.min(answered?.at ?? Infinity, pressedAt + BOUND_MS);
    expect(
      network.sends.filter(
        (send) => send.at > endedAt && send.key !== undefined && network.keys.has(send.key)
      ),
      "the page sends nothing under the Define key after its answer or 150 seconds"
    ).toEqual([]);
    const success = ["a", "d", "g"].includes(letter);
    expect(answered?.popover?.answer).toBe(success ? "definition" : "failure");
    if (success) {
      expect(answered?.popover?.paragraphs).toContain(MEANING);
      expect(rows).toHaveLength(1);
    } else if (letter === "f" || letter === "i") {
      expect(rows).toHaveLength(0);
      const refusal = network.sends.find((send) => (send.status ?? 0) >= 500)?.answer;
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
      // The page's record is append-only, filled by its MutationObserver and keydown listener, so
      // each read is a copy of the complete log so far.
      ui = await pageEvidence(page);
      calls = await defineCalls();
      if (fault !== undefined) lastFault = await fault.record();
      await network.settled();
    } finally {
      for (const at of ui.presses) timeline.add("press", { words: WORDS }, at);
      for (const snapshot of ui.ui) timeline.add("page", snapshot, snapshot.at);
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
        receivedT: timeline.since(call.receivedAt),
        answeredT: timeline.since(call.answeredAt),
      }));
      attached.trigger = lastFault;
      attached.sends = network.sends;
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
