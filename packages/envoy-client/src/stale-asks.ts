import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts";
import { linkFor } from "./dispatch-commands/links";
import { openAskAge } from "./dispatch-commands/render-item";
import { ownerTitle } from "./dispatch-owner";
import { writeAtomically } from "./dispatch-session-directory";
import type { EnvoyHarness } from "./envoy-config";

export { openAskAge } from "./dispatch-commands/render-item";

/**
 * The turn-end reminder of a session's old open asks, decided in one place for the three host
 * adapters that run it: the Envoy plugins of Oh My Pi, Claude Code and Codex CLI. When a main
 * agent's turn ends, the host reads the asks its session authored that are still open
 * (`GET /api/v1/asks/open?author_session=<id>`) and the session's ledger of when each ask was last
 * named, and this module answers whether to continue the turn once, with what prompt, and what the
 * ledger holds afterwards. An ask is due once it is at least the threshold old (24 hours, or what
 * `ENVOY_STALE_ASK_HOURS` says) and no reminder named it within that same span, so an ask its
 * author leaves open because its facts still hold is named again one span later rather than at the
 * end of every turn. The module makes no request and reads no clock: the host passes the snapshot,
 * the ledger and the time, so all three hosts decide the same case the same way, and a test can pin
 * each input.
 */

/** The variable that sets the age, in hours, at which an open ask is due for a check; `0` turns
 *  the check off. */
export const STALE_ASK_HOURS_VARIABLE = "ENVOY_STALE_ASK_HOURS";

/** The threshold where the variable is unset, empty or unreadable: 24 hours, the span after which
 *  a question's facts have often moved on without its author looking again. */
export const DEFAULT_STALE_ASK_SECONDS = 86_400;

/** The most asks one reminder lists. More would bury the due ones the reminder is about; the rest
 *  are counted by the overflow line, which names `dispatch open-asks`. */
const PROMPT_ASK_LIMIT = 20;

/** The most characters one reminder holds. The reminder rides a continued turn of the agent's own
 *  context, so it must stay a short read however many asks, or how long a text, a session has. */
const PROMPT_CHAR_LIMIT = 8_000;

/** How much of an owner's title a line prints: enough to tell two issues apart. */
const OWNER_CHARS = 80;

/** How much of a question's first line a line prints, the bound the run-end self-check of
 *  `packages/pi-envoy/extensions/envoy.ts` already prints a question to. */
const QUESTION_CHARS = 120;

/** Unicode line separators that end a displayed ask question. */
const LINE_SEPARATOR = /\r\n|[\r\n\u0085\u2028\u2029]/;

/**
 * The first line of `question`, with every other C0 and C1 control turned into one space and the
 * result trimmed, then cut to `maxChars` with an ellipsis as its last character. A question is a
 * person-facing text the agent wrote, and the reminder puts it in the agent's own prompt: a line
 * separator inside it would start a line the reminder did not write, and a control character would
 * move the cursor of the terminal that shows it. The run-end self-check of
 * `packages/pi-envoy/extensions/envoy.ts` (`ASK_SELF_CHECK_PROMPT`, bounded at 120) prints its
 * questions through this same function, so both prompts name one question by the same words.
 *
 * The cut counts UTF-16 code units and never ends between the two halves of a surrogate pair:
 * where the last unit it would keep is a high surrogate (an emoji standing across the cut), it
 * keeps one unit less. A lone surrogate makes the text ill formed, which the Anthropic API refuses
 * (`no low surrogate in string`), and once the prompt that holds it is in a session's context,
 * every later request of that session fails the same way. This one function cuts every head the
 * two prompts print, a question's (120), an owner's title (80, `askLine`) and each question of the
 * run-end self-check, so this one rule keeps all three well formed.
 */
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

/**
 * The age in seconds at which an open ask is due for a check, read from `ENVOY_STALE_ASK_HOURS`:
 * a positive number of hours, at least one second once floored, so a tiny value still means "every
 * ask", and `0` to turn the check off. An unset or empty variable, a value that is no positive
 * finite number, and one too large for a finite count of seconds read as the 24-hour default, so
 * a typo leaves the reminder on rather than off.
 */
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

/** What a session remembers between turns: each ask id, mapped to the ISO-8601 time a reminder
 *  last named it, which is what keeps an ask left open from being named at every turn's end. */
export interface StaleAskLedger {
  readonly prompted: Readonly<Record<string, string>>;
}

/** The host whose turn the reminder continues. Codex reaches Dispatch through a tool rather than
 *  a shell command, so its reminder says how to run the commands it names. */
export type StaleAskHost = Exclude<EnvoyHarness, "command">;

/** What a host passes beside the snapshot and the ledger: the threshold
 *  (`staleAskThresholdSeconds`), the base each link is built on (`linkBaseOf`, or undefined to
 *  print `dispatch://` references), the host's clock, read only where the snapshot's `as_of` is
 *  unreadable, and the host. */
export interface StaleAskOptions {
  readonly thresholdSeconds: number;
  readonly linkBase: string | undefined;
  readonly nowMs: number;
  readonly host: StaleAskHost;
}

/** What a host does at a turn's end: continue the turn with `prompt`, or not when it is null, and
 *  write `nextLedger` either way. `displayedDue` is the id of each due ask the prompt names, in its
 *  order, the ones `nextLedger` stamps. */
export interface StaleAskEvaluation {
  readonly prompt: string | null;
  readonly nextLedger: StaleAskLedger;
  readonly displayedDue: readonly string[];
}

/** The case of a due ask, each of which names one block of instructions in the prompt and is the
 *  tag its line carries. A due ask has its kind's case, and before it the reply's or the moved
 *  approval's where one applies, so its tag reads in the order the agent acts. */
type StaleAskCase = "REPLY" | "MOVED" | "QUESTION" | "APPROVAL";

/** The order the instruction blocks stand in, the same order a tag names its cases in. */
const CASE_ORDER: readonly StaleAskCase[] = ["REPLY", "MOVED", "QUESTION", "APPROVAL"];

/**
 * What the agent is told to do for each case. Every command and flag here is the `dispatch`
 * command's own, as its `--help` names it. The approval block never names the command that
 * rewords a question, because Dispatch refuses rewording an approval request, and the moved block
 * says that no thread reply hands a moved request back, because `dispatch comment --turn human`
 * on one leaves it waiting on the agent.
 */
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

/** How a Codex session runs the commands the reminder names, worded after claude-envoy's
 *  `CODEX_DISPATCH_NOTE`: Codex puts no plugin command on the shell's PATH. */
const CODEX_DISPATCH_NOTE =
  "This Codex session runs Dispatch through the `dispatch` tool of the `envoy` MCP server, not a " +
  "shell command. Wherever this text shows `dispatch <command> <flags>`, call the `dispatch` tool " +
  "with `args` set to the words after `dispatch`, as a list: `dispatch resolve-ask --ask <id> " +
  '--kind retracted --reason \'<why>\'` is `args: ["resolve-ask", "--ask", "<id>", "--kind", ' +
  '"retracted", "--reason", "<why>"]`.';

/** The parts of a reminder that stand whichever asks it lists. */
interface PromptFrame {
  readonly header: string;
  readonly hostNote: string | undefined;
  readonly closing: string;
}

/**
 * The reminder for `snapshot`, the session's open asks as Dispatch answered them, given `ledger`,
 * what the session remembers of earlier reminders.
 *
 * An ask is due when it is at least `thresholdSeconds` old and the ledger holds no readable time
 * for it at least `thresholdSeconds` before the snapshot's `as_of` (the host's `nowMs` where
 * `as_of` is unreadable): stamped at T, it is quiet until T plus the threshold and due again from
 * that moment. A threshold of 0 or less makes nothing due. With nothing due there is no prompt.
 *
 * The prompt lists the due asks, oldest first, then the session's other open asks, oldest first,
 * each line bounded by its fields (`sanitizeAskQuestionHead`), at most 20 lines and 8,000
 * characters in all. The header, the instruction blocks the due asks need, the closing and the
 * overflow line are reserved before any line is added, so a list that runs out of room never cuts
 * an id or an instruction: the line that does not fit ends the list, and one overflow line counts
 * it and every line after it and names `dispatch open-asks`. The blocks the prompt ends up with
 * are those of the due asks it lists. Only a listed due ask is stamped, at `as_of`, so one the
 * bounds left out is due again at the next turn's end; the ledger keeps no id the snapshot no
 * longer holds.
 */
export function evaluateStaleAsks(
  snapshot: OpenAsksResponse,
  ledger: StaleAskLedger,
  options: StaleAskOptions
): StaleAskEvaluation {
  const asks = snapshot.asks ?? [];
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
  // The most room the overflow line and the blocks can take: the line counting every ask, and the
  // blocks of every due ask. What the prompt ends up with is never longer than either.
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
  // A list with no due line has nothing to act on, so it continues no turn: only a link longer
  // than the whole bound leaves the first due ask out, and it is due again at the next turn's end.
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

/** Whether `ask` is due at `asOfMs`: old enough, and not named by a reminder within the span. An
 *  own-property read, so an id that names a property every object has is no stamp. */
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

/** Oldest first, and by id between two of one age, so one snapshot always lists in one order. */
function oldestFirst(left: OpenAsk, right: OpenAsk): number {
  if (left.age_seconds !== right.age_seconds) return right.age_seconds - left.age_seconds;
  return left.id < right.id ? -1 : left.id > right.id ? 1 : 0;
}

/** The cases of a due ask, in `CASE_ORDER`. A person's reply is the server's `human_replied` on
 *  an ask that waits on the agent and whose newest reply a user wrote, of either kind; an approval
 *  request that waits on the agent without one waits there because a newer document version moved
 *  it. */
function askCases(ask: OpenAsk): StaleAskCase[] {
  const approval = ask.kind === "approval";
  const personReplied =
    ask.waiting_on === "agent" && ask.human_replied && ask.last_reply?.author.kind === "user";
  const moved = approval && ask.waiting_on === "agent" && !personReplied;
  const cases: StaleAskCase[] = [];
  if (personReplied) cases.push("REPLY");
  if (moved) cases.push("MOVED");
  cases.push(approval ? "APPROVAL" : "QUESTION");
  return cases;
}

/** One ask's line: its tag where it is due, then its age, kind, whom it waits on, its owner, the
 *  head of its question, its id and its link. Every field a person wrote is bounded, so a line's
 *  length rests on its id and link alone. */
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
    `"${sanitizeAskQuestionHead(ask.question, QUESTION_CHARS)}"`,
    `ask ${ask.id}`,
    linkFor(ask.ref, linkBase),
  ];
  return `- ${cases === undefined ? "" : `[${cases.join(", ")}] `}${fields.join(" · ")}`;
}

/** What the reminder opens with: how many open asks the session has and how many are due. */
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

/** What the reminder ends with: when an ask left open is named again, and whose asks these are. */
function closingText(thresholdSeconds: number): string {
  return (
    "An ask you leave open because its facts still hold is named here again only after another " +
    `${openAskAge(thresholdSeconds)}. This list holds only the asks this session authored.`
  );
}

/** The line counting the asks the bounds left out, `dueCount` of them due. */
function overflowLine(count: number, dueCount: number): string {
  return (
    `+${count} more open ${count === 1 ? "ask" : "asks"} not listed here` +
    `${dueCount === 0 ? "" : ` (${dueCount} of them due for a check)`}: run \`dispatch open-asks\` ` +
    "to list every one."
  );
}

/** The reminder from its parts: the header, the host's note, the list with its overflow line, the
 *  block of each case in `cases`, and the closing. */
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

/** The file in a session's state directory that holds its ledger. */
export const STALE_ASK_LEDGER_FILE = "stale-asks.json";

/**
 * Parses `value` as a ledger, returning undefined unless `value` is a non-array object whose
 * `prompted` is also a non-array object. Any `prompted` entry whose value is not a string is
 * dropped.
 */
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

/**
 * The ledger in `dir`, or an empty one where the file is missing, unreadable or not an object
 * holding an object `prompted`. An entry whose time is not a string is dropped. A lost ledger
 * costs one reminder that names an ask early, never a turn that cannot end, so nothing here
 * throws.
 */
export function readStaleAskLedger(dir: string): StaleAskLedger {
  let parsed: unknown;
  try {
    parsed = JSON.parse(readFileSync(join(dir, STALE_ASK_LEDGER_FILE), "utf8"));
  } catch {
    return { prompted: {} };
  }
  return staleAskLedgerOf(parsed) ?? { prompted: {} };
}

/** Writes `ledger` into `dir`, making the directory owner-only where it is missing, through a
 *  temporary file and a rename (`writeAtomically`), so a host that reads it while another turn of
 *  the session writes it reads the old ledger or the new one. */
export function writeStaleAskLedger(dir: string, ledger: StaleAskLedger): void {
  mkdirSync(dir, { recursive: true, mode: 0o700 });
  writeAtomically(join(dir, STALE_ASK_LEDGER_FILE), JSON.stringify(ledger));
}

/** An object that is no array, the one shape a ledger and its `prompted` take. */
function isPlainObject(value: unknown): value is object {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
