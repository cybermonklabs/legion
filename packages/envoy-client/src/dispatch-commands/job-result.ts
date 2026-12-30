import { SPEC_CHECK_RESULT_BOUND_MS, sleep } from "@legion/contracts";
import type { ParsedCommand } from "../dispatch-command";
import { ownIdentityDispatch } from "../dispatch-config";
import { checkDispatchCall, dispatchServerUrls } from "../dispatch-execute";
import {
  AirlockRefusedError,
  AirlockTunnelRefusedError,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchServiceError,
  DispatchWriteOperation,
  DispatchWriteUnsettledError,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { resultReadBack } from "../dispatch-read-back";
import { messageFor } from "../errors";
import { printable, printableJson, printableLine } from "../runner-log";
import { ToolInputError } from "../tool-input-errors";
import { stringArg } from "./context";
import { OK, REFUSED, USAGE } from "./exit-codes";
import { specCheckResultCommand } from "./spec-check-results";

export interface JobResultIo {
  readonly cwd: string;
  readonly fetchImpl?: typeof fetch | undefined;
  readonly resultBound?: ResultBound | undefined;
  readonly userAgent?: string | undefined;
}

export function isJobResult(argv: readonly string[]): boolean {
  const [command, ...words] = argv;
  return (
    command === "result" &&
    words.some((word) => word === "--project" || word.startsWith("--project="))
  );
}

function outcomeCode(error: unknown): string {
  const last: unknown = error instanceof DispatchWriteUnsettledError ? error.last : error;
  const code = typeof last === "object" && last !== null ? Reflect.get(last, "code") : undefined;
  if (typeof code === "string" && code !== "") return code;
  return last instanceof Error ? last.name : String(last);
}

function resultFailureDetail(error: DispatchWriteUnsettledError): string | undefined {
  const { last } = error;
  if (
    !(last instanceof DispatchServiceError) ||
    error.status !== last.status ||
    error.code !== last.code
  ) {
    return undefined;
  }
  if (last.status === 400 && last.code === "RESULT_INPUT" && last.fromDispatch) {
    return last.message.slice(0, 512);
  }
  if (last.status === 403 && last.code === "COMMIT_NOT_THE_RUNS") {
    return "Dispatch reported that the submitted commit differs from the commit the job tested.";
  }
  if (last.status !== 409) return undefined;
  switch (last.code) {
    case "SPEC_FILES_REFUSED":
      return last.message;
    case "CHECK_NOT_IN_FILES":
      return last.message.slice(0, 512);
    case "CHECK_NOT_THIS_JOBS":
      return "Dispatch reported that the submitted check belongs to a different job.";
    default:
      return undefined;
  }
}

function airlockRefused(status: number, code: string | undefined, said: string): string {
  return printableJson(
    JSON.stringify({ airlock_refused: { status, code: code ?? null, said: printableLine(said) } })
  );
}

interface JobResultRecovery {
  readonly code: string;
  readonly status?: number | undefined;
  readonly detail?: string | undefined;
  readonly readBack: string | undefined;
}

export const jobResultRecoveryAdvice = {
  render(recovery: JobResultRecovery): string {
    return printableJson(
      JSON.stringify({
        write_outcome_unknown: recovery.code,
        status: recovery.status,
        detail: recovery.detail,
        read_back: recovery.readBack,
        advice:
          recovery.readBack === undefined
            ? "Find the full commit ID the job tested. Use a signed-in credential authorized to read this project to check that commit's results before submitting another write."
            : "Use a signed-in credential authorized to read this project before submitting another write.",
      })
    );
  },
};

export async function jobResultCommand(
  parsed: Extract<ParsedCommand, { readonly kind: "call" }>,
  env: Readonly<Record<string, string>>,
  io: JobResultIo,
  print: (text: string) => void,
  refuse: (text: string, code: number, tool?: string) => number,
  refuseUnset: (text: string, tool?: string) => number
): Promise<number> {
  const resolution = ownIdentityDispatch(env);
  const checked = await checkDispatchCall({
    tool: parsed.tool,
    args: parsed.args,
    cwd: io.cwd,
    env,
    serverUrls: resolution.enabled ? dispatchServerUrls(resolution) : [],
  });
  if (checked.problems.length > 0) {
    return refuse(
      new ToolInputError(parsed.tool, checked.problems.map(printable)).message,
      USAGE,
      parsed.tool
    );
  }
  if (parsed.dryRun) {
    print(printableJson(JSON.stringify(parsed.args, null, 2)));
    return OK;
  }
  if (!resolution.enabled) {
    return refuseUnset(
      `dispatch: ${printable(resolution.error ?? resolution.notice)}`,
      parsed.tool
    );
  }
  const bound = io.resultBound ?? RESULT_BOUND;
  const ended = AbortSignal.timeout(bound.totalMs);
  const lastRound = performance.now() + bound.totalMs - bound.reserveMs;
  const client = new DispatchClient(resolution.url, resolution.credential, io.fetchImpl ?? fetch, {
    signal: ended,
    deadlineMs: bound.totalMs,
    writeRetry: {
      ...DISPATCH_WRITE_RETRY,
      withinMs: Math.min(DISPATCH_WRITE_RETRY.withinMs, bound.totalMs - bound.reserveMs),
      lastAskAt: lastRound,
      runWithinMs: 0,
    },
    userAgent: io.userAgent,
  });
  const write = new DispatchWriteOperation();
  const readBack = resultReadBack(
    stringArg(checked.args, "project"),
    stringArg(checked.args, "commit"),
    stringArg(checked.args, "check")
  );
  for (;;) {
    try {
      print(printableJson((await specCheckResultCommand(client, checked.args, write)).text));
      return OK;
    } catch (error) {
      if (error instanceof DispatchWriteUnsettledError) {
        const waitMs =
          error.verification === undefined
            ? undefined
            : (error.verification.retryAfterMs ?? NOT_NOW_STEP_MS);
        if (
          waitMs !== undefined &&
          performance.now() + waitMs <= lastRound &&
          (await sleep(waitMs, ended).then(
            () => true,
            () => false
          )) &&
          performance.now() <= lastRound
        ) {
          continue;
        }
        return refuse(
          jobResultRecoveryAdvice.render({
            code: error.code,
            status: error.status,
            detail: resultFailureDetail(error),
            readBack,
          }),
          REFUSED,
          parsed.tool
        );
      }
      if (writeOutcomeUnknown(error)) {
        return refuse(
          jobResultRecoveryAdvice.render({ code: outcomeCode(error), readBack }),
          REFUSED,
          parsed.tool
        );
      }
      if (error instanceof AirlockTunnelRefusedError) {
        return refuse(
          airlockRefused(error.status, error.proxyCode, `${error.code}: ${error.message}`),
          REFUSED,
          parsed.tool
        );
      }
      if (error instanceof AirlockRefusedError) {
        return refuse(
          airlockRefused(
            error.status,
            error.code,
            `${error.code}: ${error.body}; nothing was stored`
          ),
          REFUSED,
          parsed.tool
        );
      }
      return refuse(printableLine(messageFor(error)), REFUSED, parsed.tool);
    }
  }
}

const NOT_NOW_STEP_MS = 1_000;

const RESERVE_MARGIN_MS = 2_000;

export const DISPATCH_TOKEN_CHECK_WAIT_MS = 5_000;
export const DISPATCH_PROOF_SPEND_WAIT_MS = 2_000;
const RESULT_BOUND: ResultBound = {
  totalMs: SPEC_CHECK_RESULT_BOUND_MS,
  reserveMs: 2 * DISPATCH_TOKEN_CHECK_WAIT_MS + DISPATCH_PROOF_SPEND_WAIT_MS + RESERVE_MARGIN_MS,
};

export interface ResultBound {
  readonly totalMs: number;
  readonly reserveMs: number;
}
