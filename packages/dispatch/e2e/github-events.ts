import { createHmac, randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";

import { githubSubject } from "@legion/contracts";
import { type ConsumerInfo, connect, type NatsConnection, headers as natsHeaders } from "nats";

import { webhookSecretVariable } from "./harness-github-events";
import { harnessPorts, stackValue } from "./harness-ports";
import { sql } from "./psql";
import { expect } from "./test";

export function listenerOrigin(): string {
  const port = harnessPorts().githubListener.port;
  if (port === 0) {
    throw new Error(
      "This row posts signed GitHub deliveries to the real webhook listener, which only a " +
        "DISPATCH_E2E_GITHUB_EVENTS=1 run starts (e2e/harness-github-events.ts): run the CACHE " +
        "command with DISPATCH_E2E_GITHUB_EVENTS=1 and DISPATCH_E2E_LISTENER_BIN."
    );
  }
  return `http://127.0.0.1:${port}`;
}

export async function waitForListener(): Promise<void> {
  const origin = listenerOrigin();
  await expect
    .poll(
      async () => {
        const response = await fetch(`${origin}/healthz`).catch(() => undefined);
        return response === undefined ? "" : await response.text();
      },
      { message: "the real listener's /healthz", timeout: 30_000 }
    )
    .toContain('"status":"healthy"');
}

const eventsDir = new URL("./testdata/github-provider/events/", import.meta.url);

const recordedDir = new URL("../../envoy/scripts/fixtures/github/recorded/", import.meta.url);

function example(name: string): Record<string, unknown> {
  return JSON.parse(readFileSync(new URL(name, eventsDir), "utf8")) as Record<string, unknown>;
}

function anyExample(name: string): Record<string, unknown> {
  const recorded = name.startsWith("recorded/");
  const url = new URL(
    recorded ? name.slice("recorded/".length) : name,
    recorded ? recordedDir : eventsDir
  );
  return JSON.parse(readFileSync(url, "utf8")) as Record<string, unknown>;
}

function overwritten(base: unknown, overrides: unknown): unknown {
  if (!isObject(base) || !isObject(overrides)) return overrides;
  const merged: Record<string, unknown> = { ...base };
  for (const [key, value] of Object.entries(overrides)) merged[key] = overwritten(base[key], value);
  return merged;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export interface SignedDelivery {
  readonly body: Buffer;
  readonly delivery: string;
  readonly event: string;
  readonly headers: Record<string, string>;
}

function signed(
  event: string,
  bytes: Buffer,
  options: { readonly delivery?: string; readonly secret?: string } = {}
): SignedDelivery {
  const secret = options.secret ?? stackValue(process.env, webhookSecretVariable) ?? "";
  if (secret === "") throw new Error(`the stack carries no ${webhookSecretVariable}`);
  const delivery = options.delivery ?? randomUUID();
  const signature = createHmac("sha256", secret).update(bytes).digest("hex");
  return {
    body: bytes,
    delivery,
    event,
    headers: {
      "Content-Type": "application/json",
      "User-Agent": "GitHub-Hookshot/044aadd",
      "X-GitHub-Delivery": delivery,
      "X-GitHub-Event": event,
      "X-GitHub-Hook-ID": "100000001",
      "X-GitHub-Hook-Installation-Target-ID": "100000002",
      "X-GitHub-Hook-Installation-Target-Type": "integration",
      "X-Hub-Signature-256": `sha256=${signature}`,
    },
  };
}

export function githubDelivery(
  event: string,
  example: string,
  overrides: Record<string, unknown>,
  options: { readonly delivery?: string; readonly secret?: string } = {}
): SignedDelivery {
  const body = overwritten(anyExample(example), overrides);
  return signed(event, Buffer.from(JSON.stringify(body)), options);
}

export function repositoryOverrides(fullName: string): Record<string, unknown> {
  const [owner = "", name = ""] = fullName.split("/");
  return { repository: { full_name: fullName, name, owner: { login: owner } } };
}

export function largePush(fullName: string, bytes: number): SignedDelivery {
  const base = overwritten(
    anyExample("push.commits.mutated.json"),
    repositoryOverrides(fullName)
  ) as Record<string, unknown>;
  const template = base.commits as Record<string, unknown>[];
  const commits: Record<string, unknown>[] = [];
  let size = JSON.stringify(base).length;
  for (let index = 0; size <= bytes; index++) {
    const commit = {
      ...template[index % template.length],
      id: index.toString(16).padStart(40, "0"),
    };
    commits.push(commit);
    size += JSON.stringify(commit).length + 1;
  }
  const head = { ...template[template.length - 1] };
  commits.push(head);
  return signed("push", Buffer.from(JSON.stringify({ ...base, commits, head_commit: head })));
}

export interface EventRepository {
  readonly fullName: string;
  readonly databaseId: number;
  readonly nodeId: string;
}

const repositoryExamples = {
  deleted: "repository.deleted.mutated.json",
  privatized: "repository.privatized.provider-example.json",
  publicized: "repository.publicized.provider-example.json",
  renamed: "repository.renamed.provider-example.json",
  transferred: "repository.transferred.provider-example.json",
} as const;

export type RepositoryAction = keyof typeof repositoryExamples;

function repositoryObject(
  example: Record<string, unknown>,
  repository: EventRepository,
  isPrivate: boolean
) {
  const [owner = "", name = ""] = repository.fullName.split("/");
  const exampleRepository = example.repository as Record<string, unknown>;
  return {
    ...exampleRepository,
    full_name: repository.fullName,
    html_url: `https://github.com/${repository.fullName}`,
    id: repository.databaseId,
    name,
    node_id: repository.nodeId,
    owner: { ...(exampleRepository.owner as Record<string, unknown>), login: owner },
    private: isPrivate,
  };
}

export function repositoryEvent(
  action: RepositoryAction,
  repository: EventRepository,
  options: { readonly from?: string } = {}
): Record<string, unknown> {
  const body = example(repositoryExamples[action]);
  const changes: Record<string, unknown> = {};
  const [fromOwner = "", fromName = ""] = (options.from ?? "").split("/");
  if (action === "renamed") changes.repository = { name: { from: fromName } };
  if (action === "transferred") {
    const exampleChanges = body.changes as { owner: { from: { user: Record<string, unknown> } } };
    changes.owner = { from: { user: { ...exampleChanges.owner.from.user, login: fromOwner } } };
  }
  return {
    ...body,
    action,
    ...(action === "renamed" || action === "transferred" ? { changes } : {}),
    repository: repositoryObject(body, repository, action === "privatized"),
  };
}

export function installationEvent(
  event: "installation_repositories.removed" | "installation.deleted",
  installationId: number,
  repositories: readonly EventRepository[]
): Record<string, unknown> {
  const removed = event === "installation_repositories.removed";
  const body = example(`${event}.provider-example.json`);
  const listed = repositories.map((repository) => ({
    full_name: repository.fullName,
    id: repository.databaseId,
    name: repository.fullName.split("/")[1] ?? "",
    node_id: repository.nodeId,
    private: false,
  }));
  return {
    ...body,
    installation: { ...(body.installation as Record<string, unknown>), id: installationId },
    ...(removed ? { repositories_removed: listed } : { repositories: listed }),
  };
}

export function authorizationRevoked(user: {
  readonly id: number;
  readonly login: string;
}): Record<string, unknown> {
  const body = example("github_app_authorization.revoked.provider-example.json");
  return {
    ...body,
    sender: { ...(body.sender as Record<string, unknown>), id: user.id, login: user.login },
  };
}

export type GithubEvent =
  | "repository"
  | "installation"
  | "installation_repositories"
  | "github_app_authorization"
  | "pull_request"
  | "pull_request_review"
  | "pull_request_review_comment"
  | "issue_comment"
  | "issues"
  | "push"
  | "merge_group"
  | "check_run"
  | "check_suite"
  | "workflow_run";

export interface Posted {
  readonly delivery: string;
  readonly status: number;
}

export async function postDelivery(
  event: GithubEvent,
  body: Record<string, unknown>,
  options: { readonly delivery?: string; readonly secret?: string } = {}
): Promise<Posted> {
  return postSigned(signed(event, Buffer.from(JSON.stringify(body)), options));
}

export async function postSigned(signedDelivery: SignedDelivery): Promise<Posted> {
  const response = await fetch(`${listenerOrigin()}/webhook/github`, {
    body: new Uint8Array(signedDelivery.body),
    headers: signedDelivery.headers,
    method: "POST",
  });
  await response.body?.cancel();
  return { delivery: signedDelivery.delivery, status: response.status };
}

export async function appliedEffects(delivery: string): Promise<number> {
  if (!/^[0-9a-f-]{36}$/.test(delivery))
    throw new Error(`appliedEffects takes a delivery id, not ${delivery}`);
  return Number(
    await sql(`select count(*) from applied_deliveries where delivery_id = '${delivery}'`)
  );
}

export async function waitForApplied(delivery: string, timeout = 30_000): Promise<void> {
  await expect
    .poll(() => appliedEffects(delivery), {
      message: `the durable application of delivery ${delivery}`,
      timeout,
    })
    .toBeGreaterThan(0);
}

/** The time of the CI lane's activation that activateCILane records: long before every GitHub time
 *  a row's CI deliveries carry. */
const ciLaneActivatedAt = "2000-01-01T00:00:00Z";

/** Records an activation of Dispatch's CI lane at ciLaneActivatedAt, generation 1, as the CI intake
 *  writes one from the operator's lane control (LaneControlHandler,
 *  packages/envoy/internal/dispatch/cievents/lanestart.go), but for its time, which the intake takes
 *  from the database's clock. Until an activation is recorded, Dispatch's CI record reads no head
 *  whole; after one, a fact whose GitHub source time (a check run's or check suite's
 *  `check_suite.created_at`, a workflow run attempt's `run_started_at`) is not more than 5 minutes
 *  after it, or unknown, reads incomplete. Without it every name a row feeds reads unread for
 *  read_failed. The browser rows exercise the event reader, not the cutover, so each seeds an
 *  already-serving generation instead of running the backfill. The reset empties the lane's controls. */
export async function activateCILane(): Promise<void> {
  await sql(
    `insert into ci_lane_controls
       (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at, serving)
     values (1, 'activate', 'e2e-long-ago', 'e2e', '${ciLaneActivatedAt}', 0, 0,
       'lane-control:1:e2e-long-ago', '{}', clock_timestamp(), true)`,
    `select pg_notify('dispatch_ci_serving', '')`
  );
}

/** How far Dispatch's CI intake has applied `deliveries` to Dispatch's CI record: `applied`, how
 *  many of them hold the intake's claim (an effect named ci_* in applied_deliveries, written in the
 *  transaction that writes the record's rows) with no hold of it pending (ci_event_held); and
 *  `parked`, how many it parked (ci_event_parked), which never apply. */
export async function ciApplied(
  deliveries: readonly string[]
): Promise<{ applied: number; parked: number }> {
  for (const delivery of deliveries) {
    if (!/^[0-9a-f-]{36}$/.test(delivery))
      throw new Error(`ciApplied takes delivery ids, not ${delivery}`);
  }
  const ids = deliveries.map((delivery) => `'${delivery}'`).join(", ");
  const [applied, parked] = (
    await sql(
      `select (select count(distinct a.delivery_id) from applied_deliveries a
                 where a.delivery_id in (${ids}) and a.effect like 'ci\\_%'
                   and not exists (select 1 from ci_event_held h
                                   where h.delivery_id = a.delivery_id and h.effect = a.effect))
          || '|' || (select count(*) from ci_event_parked p where p.delivery in (${ids}))`
    )
  )
    .split("|")
    .map(Number);
  return { applied: applied ?? 0, parked: parked ?? 0 };
}

/** Waits until Dispatch's CI intake has applied every one of `deliveries`, CI deliveries the row
 *  posted, to Dispatch's CI record, and parked none (ciApplied): a wait for the committed fact,
 *  never a delay. A wait given no delivery is refused, since it would wait for nothing. */
export async function waitForCIApplied(
  deliveries: readonly string[],
  timeout = 30_000
): Promise<void> {
  if (deliveries.length === 0) {
    throw new Error("waitForCIApplied takes the CI deliveries to wait for, and was given none");
  }
  await expect
    .poll(() => ciApplied(deliveries), {
      message: `Dispatch's CI intake applying the deliveries ${deliveries.join(", ")}`,
      timeout,
    })
    .toEqual({ applied: deliveries.length, parked: 0 });
}

export async function failApplicationUntilReleased(delivery: string): Promise<{
  attempts(): Promise<number>;
  release(): Promise<void>;
  remove(): Promise<void>;
}> {
  if (!/^[0-9a-f-]{36}$/.test(delivery))
    throw new Error(`failApplicationUntilReleased takes a delivery id, not ${delivery}`);
  const name = `e2e_hold_${delivery.replaceAll("-", "").slice(0, 16)}`;
  await sql(
    `create sequence ${name}_attempts`,
    `create table ${name}_switch (failing boolean not null)`,
    `insert into ${name}_switch values (true)`,
    `create function ${name}() returns trigger language plpgsql as $$ begin ` +
      `if new.delivery_id = '${delivery}' then ` +
      `perform nextval('${name}_attempts'); ` +
      `if (select failing from ${name}_switch) then raise exception 'e2e: the durable write of delivery ${delivery} is held failed'; end if; ` +
      "end if; return new; end $$",
    `create trigger ${name} before insert on applied_deliveries for each row execute function ${name}()`
  );
  return {
    attempts: async () =>
      Number(
        await sql(`select case when is_called then last_value else 0 end from ${name}_attempts`)
      ),
    release: async () => {
      await sql(`update ${name}_switch set failing = false`);
    },
    remove: async () => {
      await sql(
        `drop trigger if exists ${name} on applied_deliveries`,
        `drop function if exists ${name}()`,
        `drop table if exists ${name}_switch`,
        `drop sequence if exists ${name}_attempts`
      );
    },
  };
}

export function repositoryTopic(fullName: string): string {
  const [owner = "", repo = ""] = fullName.split("/");
  return githubSubject(owner, repo, "repository");
}

export async function stackBusConnection(): Promise<NatsConnection> {
  const url = stackValue(process.env, "DISPATCH_E2E_NATS_URLS") ?? "";
  if (url === "")
    throw new Error("the stack carries no DISPATCH_E2E_NATS_URLS: run the CACHE command");
  return connect({ servers: url });
}

export async function storedEnvelope(nc: NatsConnection, subject: string) {
  const jsm = await nc.jetstreamManager();
  const stream = await jsm.streams.find(subject);
  const stored = await jsm.streams.getMessage(stream, { last_by_subj: subject });
  return { data: stored.data, header: stored.header, seq: stored.seq, stream };
}

export async function githubLaneMark(nc: NatsConnection): Promise<{ stream: string; seq: number }> {
  const jsm = await nc.jetstreamManager();
  const stream = await jsm.streams.find(githubSubject("e2e", "mark", "pr.1"));
  const info = await jsm.streams.info(stream);
  return { seq: info.state.last_seq, stream };
}

export interface StoredDeliveryEnvelope {
  readonly subject: string;
  readonly envelope: Record<string, unknown>;
}

export async function deliveryEnvelopes(
  nc: NatsConnection,
  mark: { stream: string; seq: number },
  delivery: string
): Promise<StoredDeliveryEnvelope[]> {
  const jsm = await nc.jetstreamManager();
  const info = await jsm.streams.info(mark.stream);
  const found: StoredDeliveryEnvelope[] = [];
  for (let seq = mark.seq + 1; seq <= info.state.last_seq; seq++) {
    const stored = await jsm.streams.getMessage(mark.stream, { seq }).catch(() => undefined);
    if (stored === undefined || !stored.subject.startsWith("notifications.github.")) continue;
    const envelope = JSON.parse(new TextDecoder().decode(stored.data)) as Record<string, unknown>;
    if (envelope.source_event_id === delivery) found.push({ envelope, subject: stored.subject });
  }
  return found;
}

function subjectMatches(filter: string, subject: string): boolean {
  const filterTokens = filter.split(".");
  const tokens = subject.split(".");
  for (let index = 0; index < filterTokens.length; index++) {
    const token = filterTokens[index];
    if (token === ">") return tokens.length > index;
    if (index >= tokens.length) return false;
    if (token !== "*" && token !== tokens[index]) return false;
  }
  return filterTokens.length === tokens.length;
}

const deliveryIntakeDurable = "delivery-events";

export async function intakeConsumers(
  nc: NatsConnection,
  stream: string,
  subject: string
): Promise<ConsumerInfo[]> {
  const jsm = await nc.jetstreamManager();
  const found: ConsumerInfo[] = [];
  for await (const info of jsm.consumers.list(stream)) {
    if (info.config.durable_name !== deliveryIntakeDurable) continue;
    const filters =
      info.config.filter_subjects ??
      (info.config.filter_subject ? [info.config.filter_subject] : []);
    if (filters.length === 0 || filters.some((filter) => subjectMatches(filter, subject)))
      found.push(info);
  }
  expect(
    found.length,
    `the durable ${deliveryIntakeDurable} of ${stream} that reads ${subject}`
  ).toBeGreaterThan(0);
  return found;
}

export async function republishWithoutDedupe(
  nc: NatsConnection,
  subject: string,
  stored: {
    readonly data: Uint8Array;
    readonly header?: { keys(): string[]; values(key: string): string[] };
  }
): Promise<number> {
  const copied = natsHeaders();
  for (const key of stored.header?.keys() ?? []) {
    if (key.toLowerCase().startsWith("nats-")) continue;
    for (const value of stored.header?.values(key) ?? []) copied.append(key, value);
  }
  const ack = await nc.jetstream().publish(subject, stored.data, {
    headers: copied,
    msgID: `${randomUUID()}-duplicate`,
  });
  expect(ack.duplicate, "JetStream took the duplicate as a new message").toBe(false);
  return ack.seq;
}

export async function waitForIntakeAck(
  nc: NatsConnection,
  stream: string,
  subject: string,
  seq: number
): Promise<void> {
  await expect
    .poll(
      async () =>
        (await intakeConsumers(nc, stream, subject)).every(
          (info) => info.ack_floor.stream_seq >= seq
        ),
      { message: `the intake's acknowledgment of stream sequence ${seq}`, timeout: 60_000 }
    )
    .toBe(true);
}

export async function notificationBlackout(): Promise<{
  stats(): Promise<{ blackout: boolean; dropped: number; forwarded: number }>;
  end(): Promise<void>;
}> {
  const port = harnessPorts().pgRelay.port;
  if (port === 0)
    throw new Error(
      "no Postgres notification relay: run the CACHE command with DISPATCH_E2E_GITHUB_EVENTS=1"
    );
  const call = async (method: string, path: string) => {
    const response = await fetch(`http://127.0.0.1:${port}${path}`, { method });
    expect(response.status, `the relay's ${method} ${path}`).toBe(200);
    return (await response.json()) as { blackout: boolean; dropped: number; forwarded: number };
  };
  await call("POST", "/blackout/on");
  return {
    end: async () => {
      await call("POST", "/blackout/off");
    },
    stats: () => call("GET", "/stats"),
  };
}

export async function reconnectListeners(): Promise<number> {
  return Number(
    await sql(
      "select count(pg_terminate_backend(pid)) from pg_stat_activity where datname = current_database() " +
        "and application_name like 'dispatch-listener %'"
    )
  );
}
