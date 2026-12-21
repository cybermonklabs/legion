import type { GoingBlockData } from "../../api/types";
import type { GoingRun } from "./going-run";
import { type RunState, reasonCode, waitUntil } from "./run-states";

export interface RunStep {
  readonly id: number;
  readonly step: number | undefined;
  readonly tool: string;
  readonly label: string;
  readonly kind: string;
  readonly header: string;
  readonly count: number;
  readonly items: readonly string[];
  readonly refused: boolean;
  readonly running: boolean;
  readonly slip: boolean;
}

export interface RunEnd {
  readonly state: "waiting" | "done" | "stopped" | "failed";
  readonly reason: string;
  readonly offers: readonly string[];
  readonly issue: string;
}

/** Frames belong to a single saved turn. Prose beside tool calls is not part of its answer. */
export interface RunFrames {
  readonly state: RunState;
  readonly steps: readonly RunStep[];
  readonly replies: readonly string[];
  readonly answerLast: boolean;
  readonly callsHeader: string;
  readonly withheld: number;
  readonly waitsForPerson: boolean;
  readonly blocks: readonly GoingBlockData[];
  readonly lastEnded: number | undefined;
  readonly end: RunEnd | undefined;
  readonly waitingUntil: string | undefined;
}

export const STARTED_RUN: RunFrames = {
  answerLast: false,
  blocks: [],
  callsHeader: "",
  end: undefined,
  lastEnded: undefined,
  replies: [],
  state: "working",
  steps: [],
  waitingUntil: undefined,
  waitsForPerson: false,
  withheld: 0,
};

function textOf(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function textsOf(value: unknown): readonly string[] {
  return Array.isArray(value)
    ? value.filter((item): item is string => typeof item === "string")
    : [];
}

function numberOf(value: unknown): number | undefined {
  return typeof value === "number" ? value : undefined;
}

function nextId(run: RunFrames): number {
  return (run.steps.at(-1)?.id ?? -1) + 1;
}

function replaceStep(run: RunFrames, at: number, step: RunStep): readonly RunStep[] {
  return at === -1 ? [...run.steps, step] : run.steps.map((prior, i) => (i === at ? step : prior));
}

/** A reply can be saved after its calls' frames. Match each numbered call at most once. */
function withReplySteps(
  run: RunFrames,
  reply: number | undefined,
  tools: readonly string[],
  labels: readonly string[],
  header: string
): readonly RunStep[] {
  const named = new Set<number>();
  const added: RunStep[] = [];
  tools.forEach((tool, index) => {
    const known =
      reply === undefined
        ? undefined
        : run.steps.find(
            (step) =>
              step.step !== undefined &&
              step.step > reply &&
              step.step <= reply + tools.length &&
              step.tool === tool &&
              !named.has(step.id)
          );
    if (known !== undefined) {
      named.add(known.id);
      return;
    }
    added.push({
      count: 0,
      header,
      id: nextId(run) + added.length,
      items: [],
      kind: "",
      label: labels[index] ?? "",
      refused: false,
      running: true,
      slip: false,
      step: undefined,
      tool,
    });
  });
  return [
    ...run.steps.map((step) => (named.has(step.id) && header !== "" ? { ...step, header } : step)),
    ...added,
  ];
}

const WAIT_ENDS: Readonly<Record<string, true>> = {
  block: true,
  call: true,
  end: true,
  reply: true,
  tool: true,
};

/** Fold one v2 event. Unknown event names leave the turn unchanged. */
export function withRunFrame(before: RunFrames, name: string, data: unknown): RunFrames {
  if (typeof data !== "object" || data === null || Array.isArray(data)) return before;
  const fields = data as Record<string, unknown>;
  const run =
    WAIT_ENDS[name] === true && before.waitingUntil !== undefined
      ? { ...before, waitingUntil: undefined }
      : before;
  switch (name) {
    case "wait":
      return { ...run, waitingUntil: waitUntil(fields.until) };
    case "call": {
      const step = numberOf(fields.step);
      const header = typeof fields.text === "string" ? fields.text : run.callsHeader;
      const at = step === undefined ? -1 : run.steps.findIndex((known) => known.step === step);
      const held = run.steps[at];
      // A late call can supply its heading, but cannot reopen a tool that already finished.
      if (held?.running === false) {
        return {
          ...run,
          callsHeader: header,
          steps:
            held.header === "" && header !== ""
              ? replaceStep(run, at, { ...held, header })
              : run.steps,
        };
      }
      const started: RunStep = {
        count: 0,
        header,
        id: held?.id ?? nextId(run),
        items: [],
        kind: textOf(fields.kind),
        label: textOf(fields.label),
        refused: false,
        running: true,
        slip: false,
        step,
        tool: textOf(fields.tool),
      };
      return {
        ...run,
        callsHeader: header,
        state: "working",
        steps: replaceStep(run, at, started),
      };
    }
    case "reply": {
      const tools = textsOf(fields.tools);
      const reply = textOf(fields.text);
      const calls = tools.length > 0;
      return {
        ...run,
        answerLast: !calls && reply !== "",
        callsHeader: calls ? reply : "",
        replies: calls || reply === "" ? run.replies : [...run.replies, reply],
        state: "working",
        steps: calls
          ? withReplySteps(run, numberOf(fields.step), tools, textsOf(fields.labels), reply)
          : run.steps,
        waitsForPerson: calls ? run.waitsForPerson : fields.waits_for_person === true,
        withheld: numberOf(fields.withheld) ?? run.withheld,
      };
    }
    case "tool": {
      const tool = textOf(fields.tool);
      const step = numberOf(fields.step);
      const numbered =
        step === undefined ? -1 : run.steps.findIndex((known) => known.step === step);
      const at =
        numbered !== -1
          ? numbered
          : run.steps.findIndex(
              (known) => known.running && known.step === undefined && known.tool === tool
            );
      const ended: RunStep = {
        count: numberOf(fields.count) ?? 0,
        header: run.steps[at]?.header ?? "",
        id: run.steps[at]?.id ?? nextId(run),
        items: textsOf(fields.items),
        kind: textOf(fields.kind),
        label: textOf(fields.label),
        refused: fields.error === true,
        running: false,
        slip: fields.slip === true,
        step,
        tool,
      };
      return { ...run, lastEnded: ended.id, state: "working", steps: replaceStep(run, at, ended) };
    }
    case "block": {
      const block = data as GoingBlockData;
      const kind = block.kind;
      const namesDrawing = kind === "table" || kind === "metric" || kind === "chart";
      return {
        ...run,
        blocks: [...run.blocks, block],
        steps: namesDrawing
          ? run.steps.map((step) =>
              step.id === run.lastEnded && step.kind === "chart" ? { ...step, kind } : step
            )
          : run.steps,
      };
    }
    case "plan":
      // Display the waiting state from the stream without loading or acting on a plan.
      return { ...run, state: fields.state === "waiting" ? "waiting" : "working" };
    case "end": {
      const state = fields.state;
      if (state !== "waiting" && state !== "done" && state !== "failed" && state !== "stopped") {
        return before;
      }
      const end: RunEnd = {
        issue: textOf(fields.issue),
        offers: textsOf(fields.offers),
        reason: textOf(fields.reason),
        state,
      };
      return {
        ...run,
        end,
        state:
          state === "stopped"
            ? end.offers.includes("continue")
              ? "stopped_bound"
              : "stopped_person"
            : state,
        steps: run.steps.filter((step) => !step.running),
        waitsForPerson:
          typeof fields.waits_for_person === "boolean"
            ? fields.waits_for_person
            : run.waitsForPerson,
      };
    }
    default:
      return run;
  }
}

export function stateOfRecord(state: GoingRun["state"], reason: GoingRun["stop_reason"]): RunState {
  if (state === "queued") return "working";
  if (state !== "stopped") return state;
  switch (reasonCode(reason ?? "")) {
    case "CALL_BUDGET":
    case "OUTPUT_TOKEN_BUDGET":
    case "TIME_BUDGET":
      return "stopped_bound";
    default:
      return "stopped_person";
  }
}
