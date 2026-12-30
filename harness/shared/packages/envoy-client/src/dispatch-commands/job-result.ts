import { SPEC_CHECK_RESULT_BOUND_MS, sleep } from "@legion/contracts";
import type { ParsedCommand } from "../dispatch-command";
import { ownIdentityDispatch } from "../dispatch-config";
import { checkDispatchCall, dispatchServerUrls } from "../dispatch-execute";
import {
  AirlockRefusedError,
  AirlockTunnelRefusedError,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  tokenNotChecked,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { messageFor } from "../errors";
import { printable, printableJson, printableLine } from "../runner-log";
import { ToolInputError } from "../tool-input-errors";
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

function airlockRefused(status: number, code: string | undefined, said: string): string {
  return printableJson(
    JSON.stringify({ airlock_refused: { status, code: code ?? null, said: printableLine(said) } })
  );
}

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
  for (;;) {
    try {
      print(printableJson((await specCheckResultCommand(client, checked.args)).text));
      return OK;
    } catch (error) {
      if (error instanceof DispatchWriteLandedError) {
        print(JSON.stringify({ landed_without_answer: error.code }));
        return OK;
      }
      if (writeOutcomeUnknown(error)) {
        return refuse(
          printableJson(JSON.stringify({ write_outcome_unknown: outcomeCode(error) })),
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
      const turnedAway = notNow(error);
      if (turnedAway !== undefined) {
        if (
          performance.now() + turnedAway.waitMs <= lastRound &&
          (await sleep(turnedAway.waitMs, ended).then(
            () => true,
            () => false
          )) &&
          performance.now() <= lastRound
        ) {
          continue;
        }
        return refuse(
          printableLine(
            `${turnedAway.why}, and the ${bound.totalMs / 1_000} s this command may take leave no time to ask again: ${messageFor(error)}`
          ),
          REFUSED,
          parsed.tool
        );
      }
      return refuse(printableLine(messageFor(error)), REFUSED, parsed.tool);
    }
  }
}

function notNow(error: unknown): { readonly why: string; readonly waitMs: number } | undefined {
  if (tokenNotChecked(error)) {
    return {
      why: "Dispatch's check of the job's token turned the write away",
      waitMs: error.retryAfterMs ?? NOT_NOW_STEP_MS,
    };
  }
  return undefined;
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
