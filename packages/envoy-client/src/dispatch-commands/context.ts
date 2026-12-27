import type { BrokerOperation } from "@legion/cipher-client/token-client";
import type {
  Actor,
  Artifact,
  ArtifactUploadResponse,
  CreateArtifactInput,
  IssueComponentsInput,
  IssueComponentsMode,
  IssueDetails,
  IssuePriority,
  Sleep,
  WhoamiResponse,
} from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { urlForText } from "@legion/contracts/log-text";
import type { ActiveDispatchConfig } from "../dispatch-config";
import type { DispatchHost, ExecFn } from "../dispatch-cwd";
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  type DispatchClientOptions,
  type DispatchRunWait,
  type DispatchWriteRetry,
} from "../dispatch-http";
import type { Owner, ParsedDispatchRef } from "../dispatch-owner";
import type { AgentArtifactRef, LocalPicture, ToolImage } from "../dispatch-pictures";
import type { Reading } from "./as-of";
import { DEADLINE_PASSED, USAGE } from "./exit-codes";
import { linkBaseOf } from "./links";

export type ToolArguments = {
  readonly urgency?: unknown;
  readonly ref?: unknown;
  readonly issue?: unknown;
  readonly project?: unknown;
  readonly artifact?: unknown;
  readonly version?: unknown;
  readonly anchor?: unknown;
  readonly options?: unknown;
  readonly labels?: unknown;
  readonly blocked_by?: unknown;
  readonly external_links?: unknown;
  readonly ops?: unknown;
  readonly in_reply_to?: unknown;
  readonly message?: unknown;
  readonly images?: unknown;
} & Record<string, unknown>;

export type ExecutorEnvironment = {
  readonly LEGION_ISSUE?: string;
} & Record<string, string | undefined>;

export interface ExecuteDispatchToolInput {
  readonly tool: string;
  readonly args: ToolArguments;
  readonly cwd: string;
  readonly uploadBytes?: Uint8Array;
  readonly host: DispatchHost | undefined;
  readonly sessionId?: string;
  readonly sessionTitle?: string;
  readonly config: Pick<ActiveDispatchConfig, "url" | "credential" | "publicUrl">;
  readonly signal?: AbortSignal;
  readonly env?: ExecutorEnvironment;
  readonly fetchImpl?: typeof fetch;
  readonly writeRetry?: DispatchWriteRetry;
  readonly sleep?: Sleep;
  readonly userAgent?: string;
  readonly onRunWait?: (wait: DispatchRunWait) => void;
  readonly exec?: ExecFn;
  readonly subscriptions?: () => Promise<readonly string[] | null>;
  readonly dryRun?: boolean;
  readonly deadlineAt?: number;
  readonly idempotencyKey?: string;
  readonly operation?: BrokerOperation;
}

export interface DispatchToolResult {
  readonly text: string;
  readonly details: Record<string, unknown>;
  readonly body?: Uint8Array;
  readonly images?: readonly ToolImage[];
  readonly warnings?: readonly string[];
  readonly refused?: boolean;
}

export interface DryRunContext {
  readonly tool: string;
  readonly args: ToolArguments;
  readonly cwd: string;
  readonly uploadBytes?: Uint8Array<ArrayBuffer>;
  readonly client: () => DispatchClient;
  readonly deadline: AbortSignal;
  readonly deadlineMs: number;
}

export const DRY_RUN_DEADLINE_MS = 5_000;

export function askOnceWithinDryRun(deadlineMs = DRY_RUN_DEADLINE_MS): DispatchClientOptions {
  return { deadlineMs, retryNoRoute: false, writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [] } };
}

/** The longest wait a timer holds: past it a timer fires at once, which would end every request. */
export const LONGEST_DEADLINE_MS = 2 ** 31 - 1;

export interface DeadlineRefusal {
  readonly text: string;
  readonly code: number;
}

export function deadlineAtRefusal(
  command: string,
  deadlineAt: number,
  now: number
): DeadlineRefusal | undefined {
  const leftMs = deadlineAt - now;
  const named = `--deadline-at ${deadlineAt} (${new Date(deadlineAt).toISOString()})`;
  if (leftMs < 1) {
    return {
      text: `dispatch ${command} was not called: its deadline, ${named}, passed ${-leftMs} ms before it started, so nothing was sent.`,
      code: DEADLINE_PASSED,
    };
  }
  if (leftMs <= LONGEST_DEADLINE_MS) return undefined;
  return {
    text: `dispatch ${command} was not called: its deadline, ${named}, is ${leftMs} ms away, more than the ${LONGEST_DEADLINE_MS} ms a timer can wait. --deadline-at takes milliseconds since the Unix epoch.`,
    code: USAGE,
  };
}

export function withinDeadline(
  deadlineAt: number | undefined,
  options: DispatchClientOptions
): DispatchClientOptions {
  if (deadlineAt === undefined) return options;
  const leftMs = deadlineAt - Date.now();
  const ends =
    leftMs < 1
      ? AbortSignal.abort(
          new DOMException(
            `The deadline --deadline-at ${deadlineAt} passed before this request, so it was not sent.`,
            "TimeoutError"
          )
        )
      : AbortSignal.timeout(leftMs);
  const signal = AbortSignal.any(
    [ends, options.signal, options.operation?.signal].filter(
      (given): given is AbortSignal => given !== undefined
    )
  );
  return {
    ...options,
    signal,
    ...(options.operation === undefined
      ? {}
      : { operation: { signal, owe: options.operation.owe } }),
    deadlineMs: Math.max(1, Math.min(leftMs, options.deadlineMs ?? leftMs)),
  };
}

export type DryRunVerdict =
  | { readonly kind: "refused"; readonly refusal: Error }
  | { readonly kind: "passed"; readonly warning?: string };

export interface ResolvedArtifact {
  readonly owner: Owner;
  readonly issue?: IssueDetails;
  readonly artifact: Artifact;
  readonly retired?: true;
}
export interface OwnerResolution {
  readonly args: ToolArguments;
  readonly ref: ParsedDispatchRef | null;
  readonly owner: Owner | null;
  readonly agentArtifact?: AgentArtifactRef;
  readonly ownerMissing?: true;
}
export interface CheckedCall {
  readonly problems: string[];
  readonly owner: OwnerResolution;
  readonly args: ToolArguments;
  readonly pictures: LocalPicture[];
}

export type WhoamiOriginsFn = () => Promise<Pick<WhoamiResponse, "origins">>;

export interface DispatchCallCheckInput
  extends Pick<
    ExecuteDispatchToolInput,
    "tool" | "args" | "cwd" | "env" | "exec" | "idempotencyKey"
  > {
  readonly serverUrls: readonly string[];
  readonly whoami?: WhoamiOriginsFn;
}
export function stringArg(args: Record<string, unknown>, name: string): string {
  const value = args[name];
  if (typeof value !== "string") throw new Error(`${name} is required`);
  return value;
}

export function numberArg(args: Record<string, unknown>, name: string): number {
  const value = args[name];
  if (typeof value !== "number") throw new Error(`${name} is required`);
  return value;
}

export function optionalString(args: Record<string, unknown>, name: string): string | undefined {
  const value = args[name];
  return typeof value === "string" ? value : undefined;
}

export function optionalNullableString(
  args: Record<string, unknown>,
  name: string
): string | null | undefined {
  const value = args[name];
  if (value === null) return null;
  return typeof value === "string" ? value : undefined;
}

export function optionalBoolean(args: Record<string, unknown>, name: string): boolean | undefined {
  const value = args[name];
  return typeof value === "boolean" ? value : undefined;
}

export function optionalNumber(args: Record<string, unknown>, name: string): number | undefined {
  const value = args[name];
  return typeof value === "number" ? value : undefined;
}

export function optionalPrecondition<Guard>(args: Record<string, unknown>): Guard | undefined {
  const { precondition } = args;
  if (typeof precondition !== "object" || precondition === null) return undefined;
  return precondition as Guard;
}

export function defined<K extends string, V>(name: K, value: V | undefined): { [P in K]?: V } {
  return (value === undefined ? {} : { [name]: value }) as { [P in K]?: V };
}

export function optionalStringArray(
  args: Record<string, unknown>,
  name: string
): string[] | undefined {
  const value = args[name];
  return Array.isArray(value) ? (value as string[]) : undefined;
}

export function optionalPriority(
  args: Record<string, unknown>,
  name: string
): IssuePriority | null | undefined {
  const value = args[name];
  if (value === null) return null;
  return typeof value === "number" ? (value as IssuePriority) : undefined;
}

export function optionalPriorityFilter(
  args: Record<string, unknown>,
  name: string
): (IssuePriority | "none")[] | undefined {
  const value = args[name];
  return Array.isArray(value)
    ? (value as (IssuePriority | null)[]).map((item) => item ?? "none")
    : undefined;
}

export function optionalComponents(
  args: Record<string, unknown>,
  name: string
): IssueComponentsInput | undefined {
  const value = args[name];
  if (typeof value !== "object" || value === null) return undefined;
  const input = value as { mode: IssueComponentsMode; ids?: string[]; reason?: string };
  return {
    mode: input.mode,
    ...(input.ids === undefined ? {} : { ids: input.ids }),
    ...(input.reason === undefined ? {} : { reason: input.reason }),
  };
}
export function asObject(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : null;
}

export interface SessionContext {
  readonly input: ExecuteDispatchToolInput;
  readonly args: ToolArguments;
  readonly ownerArguments: OwnerResolution;
  readonly pictures: LocalPicture[];
  readonly configUrl: string;
  readonly linkBase: string | undefined;
  readonly hostSession: string | undefined;
  newClient(options?: DispatchClientOptions): DispatchClient;
}

export interface CommandContext extends SessionContext {
  readonly client: DispatchClient;
  readonly actor: Actor;
  readonly owner: Owner | null;
  documentOwner(): Owner;
  resolveDocument(owner: Owner, reference: string | undefined): Promise<ResolvedArtifact>;
  issue(): string;
  postWithPictures(
    text: string,
    owner: string,
    upload: (upload: CreateArtifactInput) => Promise<ArtifactUploadResponse>
  ): Promise<string>;
  writePictures(resolved: ResolvedArtifact | undefined, text: string): Promise<string>;
  readonly shown: Set<string> | undefined;
}

export type ReadingContext<C extends SessionContext> = C & { readonly reading: Reading };

export type DispatchCommand = (context: CommandContext) => Promise<DispatchToolResult>;

export function dispatchClientFor(
  input: Pick<
    ExecuteDispatchToolInput,
    | "config"
    | "fetchImpl"
    | "signal"
    | "writeRetry"
    | "sleep"
    | "userAgent"
    | "onRunWait"
    | "deadlineAt"
    | "operation"
  >,
  options: DispatchClientOptions = {}
): DispatchClient {
  return new DispatchClient(
    input.config.url,
    input.config.credential,
    input.fetchImpl ?? fetch,
    withinDeadline(input.deadlineAt, {
      signal: input.signal,
      operation: input.operation,
      writeRetry: input.writeRetry,
      sleep: input.sleep,
      userAgent: input.userAgent,
      onRunWait: input.onRunWait,
      ...options,
    })
  );
}

export function sessionContext(
  input: ExecuteDispatchToolInput,
  checked: CheckedCall
): SessionContext {
  const { url } = input.config;
  const configUrl = urlForText(url, "the configured Dispatch URL");
  return {
    input,
    args: checked.args,
    ownerArguments: checked.owner,
    pictures: checked.pictures,
    configUrl,
    linkBase: linkBaseOf(input.config.publicUrl ?? url),
    hostSession: input.sessionId === undefined ? undefined : goTrimSpace(input.sessionId),
    newClient: (options = {}) => dispatchClientFor(input, options),
  };
}
