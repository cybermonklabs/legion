import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import {
  CARD,
  type Fault,
  killedAfterTheAcceptance,
  ownRecords,
  type Run,
  requestsWith,
  type Sent,
  type Subject,
  send,
  sharedFaults,
} from "./host-records-claude-accepted-before-note";
import { eligible, type Json, jsonl, rowText, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const RESULT_MS = 120_000;
const NOT_KNOWN = /\b(?:not known|unknown)\b/i;

interface Command {
  readonly mark: string;
  readonly text: string;
}

/** Gives the session a command of its own whose runs the model counts. */
function commandOf({ scenarios, host }: Run, label: string): Command {
  const mark = randomUUID();
  const name = `hr-${label}-${mark}`;
  host.files[`config/commands/${name}.md`] =
    `---\ndescription: Count a command of the acceptance proof.\nallowed-tools: Bash\n---\n!\`${scenarios.model.command(mark)}\`\n`;
  return { mark, text: `/${name}` };
}

/** What the sender reads on Dispatch: the command's result, where it has one, and each reply. */
async function toldOf({ scenarios, host }: Run, id: string): Promise<Json> {
  assert(/^[0-9a-f-]{36}$/.test(id));
  const [attempt] = await host.dispatchSql(
    `select row_to_json(t) from (select command_outcome from public.message_deliveries where message_id = '${id}' order by attempt desc limit 1) t`
  );
  const { replies = [] } = await scenarios.relay.messageThread(id);
  return {
    outcome: attempt?.command_outcome ?? null,
    replies: (replies as Json[])
      .filter(({ in_reply_to }) => in_reply_to === id)
      .map(({ body }) => body),
  };
}

/** Sends a command that has to run, and waits until it ran once and Dispatch has its result. */
async function runs(run: Run, { mark, text }: Command): Promise<void> {
  const { relay, model } = run.scenarios;
  const { id, delivery } = await send(run, text);
  const outcome = await until(
    `Dispatch to hold the result of ${text}`,
    async () => (await toldOf(run, id)).outcome ?? undefined,
    RESULT_MS
  );
  await relay.done(delivery);
  assert.deepEqual(
    { ran: model.ran(mark), outcome },
    { ran: 1, outcome: "ran" },
    `${text} did not run once`
  );
}

async function outcomeOf(run: Run, { id, words }: Sent, mark: string): Promise<Json> {
  const { scenarios, host } = run;
  const formOf = (text: string): string => {
    if (CARD.test(text)) return "card";
    return text.includes(`<command-name>${words}</command-name>`) ? "command" : "own words";
  };
  const { message } = await scenarios.relay.messageThread(id);
  return {
    at: Date.now(),
    rows: jsonl(readFileSync(host.localTranscript(), "utf8"))
      .filter(
        (row) =>
          eligible(row, host.id) && [id, words].some((text) => rowText(row).includes(text))
      )
      .map((row) => ({ uuid: row.uuid, form: formOf(rowText(row)), text: rowText(row) })),
    ...(await ownRecords(host, id)),
    attempts: message?.deliveries ?? [],
    ran: scenarios.model.ran(mark),
    told: await toldOf(run, id),
    modelRequests: requestsWith(scenarios, words),
  };
}

function faultsOf({ host }: Run, seen: Json): Fault[] {
  const { rows, ran, told, completions } = seen;
  const { outcome, replies } = told;
  const faults = sharedFaults(host, seen);
  if (ran !== 0)
    faults.push({ code: "ran", text: `A command that the base had asked for ran ${ran} times` });
  if (rows.some(({ form }: Json) => form === "card"))
    faults.push({ code: "card", text: "The agent got a card for a person's command" });
  if (rows.some(({ form }: Json) => form !== "card"))
    faults.push({ code: "own-words", text: "The conversation shows a command that must not run" });
  const [completion, ...more] = completions;
  if (
    more.length > 0 ||
    completion?.payload.confirmation !== "confirmed" ||
    completion.payload.identity.person.attempt !== 1 ||
    completion.payload.outcome.kind !== "answered-command" ||
    completion.payload.outcome.answer.commandOutcome !== "not-known"
  )
    faults.push({
      code: "not-confirmed",
      text: `The command has ${completions.length} completions, and not one confirmed one that says its result is not known`,
    });
  if (outcome !== null || replies.length !== 1 || !NOT_KNOWN.test(replies[0]))
    faults.push({
      code: "not-told",
      text: `The person did not read once that the command's result is not known: Dispatch has the result ${outcome} and ${replies.length} replies`,
    });
  return faults;
}

/** A command that the base had only asked for does not run and does not show, and the person reads that its result is not known. */
function acceptedCommand(run: Run): Subject {
  const before = commandOf(run, "before");
  const accepted = commandOf(run, "accepted");
  const after = commandOf(run, "after");
  return {
    words: accepted.text,
    warmUp: () => runs(run, before),
    outcomeOf: (sent) => outcomeOf(run, sent, accepted.mark),
    faultsOf: (seen) => faultsOf(run, seen),
    after: () => runs(run, after),
  };
}

/** The base release is killed after Dispatch accepted a person's command as its turn, and before the base started or noted it. */
export function claudeKilledAfterAcceptedCommand(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  return killedAfterTheAcceptance(scenarios, dir, isAtTerminal, acceptedCommand);
}
