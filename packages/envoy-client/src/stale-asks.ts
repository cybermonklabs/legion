import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { OpenAsk, OpenAsks } from "./ask-reads";
import { orLeftOut } from "./dispatch-commands/as-of";
import { linkFor } from "./dispatch-commands/links";
import { openAskAge } from "./dispatch-commands/render-item";
import { ownerTitle } from "./dispatch-owner";
import { writeAtomically } from "./dispatch-session-directory";
import type { EnvoyHarness } from "./envoy-config";

export type { OpenAsk, OpenAsks } from "./ask-reads";
export { orLeftOut } from "./dispatch-commands/as-of";
export { openAskAge } from "./dispatch-commands/render-item";

export const STALE_ASK_HOURS_VARIABLE = "ENVOY_STALE_ASK_HOURS";

export const DEFAULT_STALE_ASK_SECONDS = 86_400;

const PROMPT_ASK_LIMIT = 20;

const PROMPT_CHAR_LIMIT = 8_000;

const OWNER_CHARS = 80;

const QUESTION_CHARS = 120;

const LINE_SEPARATOR = /\r\n|[\r\n\u0085\u2028\u2029]/;

export function sanitizeAskQuestionHead(question: string, maxChars = QUESTION_CHARS): string {
  const firstLineEnd = question.search(LINE_SEPARATOR);
  const firstLine = firstLineEnd === -1 ? question : question.slice(0, firstLineEnd);
  let normalized: string[] | undefined;
  let segmentStart = 0;
  for (let index = 0; index < firstLine.length; index += 1) {
    const codePoint = firstLine.charCodeAt(index);
    if (codePoint > 0x1f && (codePoint < 0x7f || codePoint > 0x9f)) continue;
    normalized ??= [];
    normalized.push(firstLine.slice(segmentStart, index), " ");
    segmentStart = index + 1;
  }
  const head = (
    normalized === undefined ? firstLine : `${normalized.join("")}${firstLine.slice(segmentStart)}`
  ).trim();
  if (head.length <= maxChars) return head;
  const kept = maxChars - 1;
  const lastKept = head.charCodeAt(kept - 1);
  const cut = lastKept >= 0xd800 && lastKept <= 0xdbff ? kept - 1 : kept;
  return `${head.slice(0, cut)}…`;
}

export function staleAskThresholdSeconds(
  env: Readonly<Record<string, string | undefined>>
): number {
  const value = env[STALE_ASK_HOURS_VARIABLE]?.trim();
  if (value === undefined || value === "") return DEFAULT_STALE_ASK_SECONDS;
  const hours = Number(value);
  if (hours === 0) return 0;
  const seconds = Math.floor(hours * 3600);
  if (!Number.isFinite(seconds) || hours < 0) return DEFAULT_STALE_ASK_SECONDS;
  return Math.max(1, seconds);
}

export interface StaleAskLedger {
  readonly prompted: Readonly<Record<string, string>>;
}

export type StaleAskHost = Exclude<EnvoyHarness, "command">;

export interface StaleAskOptions {
  readonly thresholdSeconds: number;
  readonly linkBase: string | undefined;
  readonly nowMs: number;
  readonly host: StaleAskHost;
}

export interface StaleAskEvaluation {
  readonly prompt: string | null;
  readonly nextLedger: StaleAskLedger;
  readonly displayedDue: readonly string[];
}

type StaleAskCase = "REPLY" | "MOVED" | "QUESTION" | "APPROVAL";

const CASE_ORDER: readonly StaleAskCase[] = ["REPLY", "MOVED", "QUESTION", "APPROVAL"];

const CASE_INSTRUCTIONS: Readonly<Record<StaleAskCase, string>> = {
  REPLY:
    "[REPLY] The person replied in the ask's thread, so the ask waits on you. Answer that reply in " +
    "the same thread first: `dispatch comment --issue <KEY> --reply-to-ask <id> --body '<your " +
    "answer>'`, or, for an ask on a project document, `dispatch comment --project <PROJECT> " +
    "--artifact <document> --reply-to-ask <id> --body '<your answer>'` (`dispatch comment --help` " +
    "says more). Then handle the ask as its other tag says.",
  MOVED:
    "[MOVED] An approval request that waits on you with no reply from the person: a document it " +
    "names moved past the version the person was asked to approve. A reply in its thread does not " +
    "hand it back to the person; `dispatch request-approval` for the same document set does, once " +
    "the person has agreed to every point, as [APPROVAL] says. If it is no longer needed, close it " +
    "with `dispatch resolve-ask` instead.",
  QUESTION:
    "[QUESTION] A question: check whether the facts it rests on still hold. If they changed, " +
    "rewrite it in place with `dispatch edit-ask --ask <id>` and at least one changed field: " +
    "`--question '<text>'`, `--option '<label>: <description>'` (once per option) or " +
    "`--options-json '<json>'`, or `--urgency low|med|high|blocking`. If it is no longer needed, " +
    "close it with `dispatch resolve-ask --ask <id> --kind resolved|retracted --reason '<why>'`: " +
    "resolved where you found the answer, retracted where it is moot. If its facts still hold, " +
    "leave it open.",
  APPROVAL:
    "[APPROVAL] An approval request: Dispatch refuses any rewording of one, so leave its text as " +
    "it is. Check the version of each document it names against the version the person was asked " +
    "to approve, and change a document only where it needs it, with `dispatch doc-edit`; a change " +
    "moves the request to you. A request that waits on you goes back to the person only through " +
    "`dispatch request-approval --summary '<what changed>'` for the same document set, once the " +
    "person has agreed to every point: `--issue <KEY>` for an issue's spec, with " +
    "`--include-verification` where the request carried the Verification document; `--issue <KEY> " +
    "--artifact <document>` for another document of the issue; `--project <PROJECT> --artifact " +
    "<document>` for a project document. If it is no longer needed, close it with `dispatch " +
    "resolve-ask --ask <id> --kind resolved|retracted --reason '<why>'`. If it still holds as " +
    "asked, leave it open.",
};

const CODEX_DISPATCH_NOTE =
  "This Codex session runs Dispatch through the `dispatch` tool of the `envoy` MCP server, not a " +
  "shell command. Wherever this text shows `dispatch <command> <flags>`, call the `dispatch` tool " +
  "with `args` set to the words after `dispatch`, as a list: `dispatch resolve-ask --ask <id> " +
  '--kind retracted --reason \'<why>\'` is `args: ["resolve-ask", "--ask", "<id>", "--kind", ' +
  '"retracted", "--reason", "<why>"]`.';

interface PromptFrame {
  readonly header: string;
  readonly hostNote: string | undefined;
  readonly closing: string;
}

export function evaluateStaleAsks(
  snapshot: OpenAsks,
  ledger: StaleAskLedger,
  options: StaleAskOptions
): StaleAskEvaluation {
  const { asks } = snapshot;
  const parsedAsOf = Date.parse(snapshot.as_of);
  const asOfMs = Number.isFinite(parsedAsOf) ? parsedAsOf : options.nowMs;
  const present = new Set(asks.map((ask) => ask.id));
  const kept = Object.entries(ledger.prompted).filter(([id]) => present.has(id));
  const due = asks
    .filter((ask) => isDue(ask, ledger, asOfMs, options.thresholdSeconds))
    .sort(oldestFirst);
  if (due.length === 0) {
    return { prompt: null, nextLedger: { prompted: Object.fromEntries(kept) }, displayedDue: [] };
  }
  const dueAsks = new Set(due);
  const others = asks.filter((ask) => !dueAsks.has(ask)).sort(oldestFirst);
  const frame: PromptFrame = {
    header: headerText(due.length, asks.length, options.thresholdSeconds),
    hostNote: options.host === "codex" ? CODEX_DISPATCH_NOTE : undefined,
    closing: closingText(options.thresholdSeconds),
  };
  const reservedOverflow = overflowLine(asks.length, due.length);
  const reservedCases = new Set(due.flatMap(askCases));
  const dueLines: string[] = [];
  const otherLines: string[] = [];
  const displayedDue: string[] = [];
  const listedCases = new Set<StaleAskCase>();
  for (const ask of [...due, ...others]) {
    if (dueLines.length + otherLines.length === PROMPT_ASK_LIMIT) break;
    const cases = dueAsks.has(ask) ? askCases(ask) : undefined;
    const line = askLine(ask, cases, options.linkBase);
    const lines = cases === undefined ? otherLines : dueLines;
    lines.push(line);
    if (
      composePrompt(frame, dueLines, otherLines, reservedOverflow, reservedCases).length >
      PROMPT_CHAR_LIMIT
    ) {
      lines.pop();
      break;
    }
    if (cases !== undefined) {
      displayedDue.push(ask.id);
      for (const each of cases) listedCases.add(each);
    }
  }
  if (displayedDue.length === 0) {
    return { prompt: null, nextLedger: { prompted: Object.fromEntries(kept) }, displayedDue: [] };
  }
  const leftOut = asks.length - dueLines.length - otherLines.length;
  const prompt = composePrompt(
    frame,
    dueLines,
    otherLines,
    leftOut === 0 ? undefined : overflowLine(leftOut, due.length - displayedDue.length),
    listedCases
  );
  const stamp = new Date(asOfMs).toISOString();
  return {
    prompt,
    nextLedger: {
      prompted: Object.fromEntries([...kept, ...displayedDue.map((id) => [id, stamp] as const)]),
    },
    displayedDue,
  };
}

function isDue(
  ask: OpenAsk,
  ledger: StaleAskLedger,
  asOfMs: number,
  thresholdSeconds: number
): boolean {
  if (thresholdSeconds <= 0 || !(ask.age_seconds >= thresholdSeconds)) return false;
  const recorded = Object.hasOwn(ledger.prompted, ask.id) ? ledger.prompted[ask.id] : undefined;
  if (recorded === undefined) return true;
  const stampedMs = Date.parse(recorded);
  return !Number.isFinite(stampedMs) || asOfMs - stampedMs >= thresholdSeconds * 1000;
}

function oldestFirst(left: OpenAsk, right: OpenAsk): number {
  if (left.age_seconds !== right.age_seconds) return right.age_seconds - left.age_seconds;
  return left.id < right.id ? -1 : left.id > right.id ? 1 : 0;
}

function askCases(ask: OpenAsk): StaleAskCase[] {
  const approval = ask.kind === "approval";
  const personReplied = ask.waiting_on === "agent" && ask.last_reply?.author.kind === "user";
  const moved = approval && ask.waiting_on === "agent" && !personReplied;
  const cases: StaleAskCase[] = [];
  if (personReplied) cases.push("REPLY");
  if (moved) cases.push("MOVED");
  cases.push(approval ? "APPROVAL" : "QUESTION");
  return cases;
}

function askLine(
  ask: OpenAsk,
  cases: readonly StaleAskCase[] | undefined,
  linkBase: string | undefined
): string {
  const owner = sanitizeAskQuestionHead(ownerTitle(ask.owner), OWNER_CHARS);
  const fields = [
    openAskAge(ask.age_seconds),
    ask.kind === "approval" ? "approval" : "question",
    ask.waiting_on === "agent" ? "waiting on agent" : "waiting on human",
    ...(owner === "" ? [] : [owner]),
    `"${sanitizeAskQuestionHead(orLeftOut(ask.question, undefined), QUESTION_CHARS)}"`,
    `ask ${ask.id}`,
    linkFor(ask.ref, linkBase),
  ];
  return `- ${cases === undefined ? "" : `[${cases.join(", ")}] `}${fields.join(" · ")}`;
}

function headerText(dueCount: number, askCount: number, thresholdSeconds: number): string {
  const verb = dueCount === 1 ? "is" : "are";
  return (
    "Before you end this turn, check the old asks you have open in Dispatch. " +
    `Of the ${askCount} open ${askCount === 1 ? "ask" : "asks"} this session authored, ` +
    `${dueCount} ${verb} at least ${openAskAge(thresholdSeconds)} old and due for a check: for ` +
    "each, decide whether to rewrite it, hand it back, close it or leave it open, following the " +
    "cases its tag names below."
  );
}

function closingText(thresholdSeconds: number): string {
  return (
    "An ask you leave open because its facts still hold is named here again only after another " +
    `${openAskAge(thresholdSeconds)}. This list holds only the asks this session authored.`
  );
}

function overflowLine(count: number, dueCount: number): string {
  return (
    `+${count} more open ${count === 1 ? "ask" : "asks"} not listed here` +
    `${dueCount === 0 ? "" : ` (${dueCount} of them due for a check)`}: run \`dispatch open-asks\` ` +
    "to list every one."
  );
}

function composePrompt(
  frame: PromptFrame,
  dueLines: readonly string[],
  otherLines: readonly string[],
  overflow: string | undefined,
  cases: ReadonlySet<StaleAskCase>
): string {
  const list = [
    ...(dueLines.length === 0
      ? []
      : ["Due for a check, each tagged with the cases below that apply to it:", ...dueLines]),
    ...(otherLines.length === 0 ? [] : ["Your other open asks, not due now:", ...otherLines]),
    ...(overflow === undefined ? [] : [overflow]),
  ];
  return [
    frame.header,
    ...(frame.hostNote === undefined ? [] : [frame.hostNote]),
    ...(list.length === 0 ? [] : [list.join("\n")]),
    ...CASE_ORDER.filter((each) => cases.has(each)).map((each) => CASE_INSTRUCTIONS[each]),
    frame.closing,
  ].join("\n\n");
}

export const STALE_ASK_LEDGER_FILE = "stale-asks.json";

export function staleAskLedgerOf(value: unknown): StaleAskLedger | undefined {
  if (!isPlainObject(value) || !("prompted" in value) || !isPlainObject(value.prompted)) {
    return undefined;
  }
  return {
    prompted: Object.fromEntries(
      Object.entries(value.prompted).filter(
        (entry): entry is [string, string] => typeof entry[1] === "string"
      )
    ),
  };
}

export function readStaleAskLedger(dir: string): StaleAskLedger {
  let parsed: unknown;
  try {
    parsed = JSON.parse(readFileSync(join(dir, STALE_ASK_LEDGER_FILE), "utf8"));
  } catch {
    return { prompted: {} };
  }
  return staleAskLedgerOf(parsed) ?? { prompted: {} };
}

export function writeStaleAskLedger(dir: string, ledger: StaleAskLedger): void {
  mkdirSync(dir, { recursive: true, mode: 0o700 });
  writeAtomically(join(dir, STALE_ASK_LEDGER_FILE), JSON.stringify(ledger));
}

function isPlainObject(value: unknown): value is object {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
