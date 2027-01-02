import { constants } from "node:os";
import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/contracts";
import { ENVOY_PRESENCE_PROTOCOL, type SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { agentHubTokens, endOfAgentToken, HubTokenRefusedError } from "./agent-hub-token";
import {
  inboundTimestamp,
  isUserTurnCandidate,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
  type WholeBody,
} from "./delivery";
import { REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import type { ActiveDispatchConfig } from "./dispatch-config";
import { DispatchClient, DispatchServiceError, DispatchWriteUnsettledError } from "./dispatch-http";
import { messageFor } from "./errors";
import { isOtherSessionsSubject } from "./host/follows";
import { MAY_BE_A_REPEAT } from "./host/identity";
import {
  changesAnsweredWords,
  changesSilentWords,
  ciEventWords,
  daemonLines,
  FOLLOWS_GONE,
  GIVEN_AGAIN,
  gapWords,
  HANDLED_ELSEWHERE,
  leavesOutWords,
  lossWords,
  mailSilentWords,
  movedWords,
  movingWords,
  refusedWords,
  sessionWords,
  silentWords,
  startOf,
  statusWords,
  takenOnWords,
  unreadableWords,
} from "./host/session-mail-words";
import { ListenInbox } from "./listen-inbox";
import { takePlace } from "./listen-place";
import { ListenRecord, sessionKey } from "./listen-record";
import { machineID, machineLabel } from "./machine";
import { type NativeClock, systemClock } from "./native/clock";
import type { RoleGiven, SessionGiven, SessionMailNotice, SessionNews } from "./native/host";
import { brokerSignIn, openSessionMail } from "./native/mail-open";

const CLOSE_MS = 5_000;
const SIGNALS = ["SIGINT", "SIGTERM", "SIGHUP"] as const;

export interface ListenOptions {
  readonly server: string;
  readonly follow: readonly string[];
  readonly session: string;
  /** The session's state directory. */
  readonly directory: string;
  readonly config: Pick<ActiveDispatchConfig, "url" | "credential">;
  readonly cwd: string;
  readonly version: string;
  readonly userAgent?: string | undefined;
  readonly fetchImpl: typeof fetch;
  /** Takes what the command says of itself. */
  readonly say: (text: string) => void;
  readonly dial?: (options: ConnectionOptions) => Promise<NatsConnection>;
  readonly clock?: NativeClock;
}

type Message = Extract<SessionGiven, { readonly kind: "message" }>;

const RECORD_LOST =
  "The record of what this session has received was lost. A message that you have read can come again.";

const notTakenWords = (writtenAt: number): string =>
  `Dispatch did not confirm this message as new input, so it can be old. It was written at ${inboundTimestamp(writtenAt)}. Read it, and ask its writer before you act on it.`;

function keyOf(item: SessionGiven): string {
  switch (item.kind) {
    case "message":
      return item.givenAgain ? `${item.mail.message_id} ${item.givenAt}` : item.mail.message_id;
    case "unreadable":
      return item.messageId;
    case "gap":
      return item.gap.gap_id;
  }
}

/** Receives the session's messages until a signal or a refusal for good. It leaves each for `--next`, and
 *  confirms it to Envoy after that. */
export async function listen(options: ListenOptions): Promise<number> {
  const { clock = systemClock, config, directory, server, session } = options;
  const place = await takePlace(directory, "listen");
  if ("pid" in place) {
    options.say(`This session has a dispatch listen already, in process ${place.pid}.`);
    return USAGE;
  }
  const life = new AbortController();
  const ended = Promise.withResolvers<number>();
  let isEnding = false;
  let lastSaid = "";
  const say = (text: string): void => {
    if (isEnding || text === lastSaid) return;
    lastSaid = text;
    options.say(text);
  };
  const finish = (code: number): void => {
    isEnding = true;
    ended.resolve(code);
  };
  const stops = SIGNALS.map((signal) => {
    const stop = () => finish(128 + constants.signals[signal]);
    process.once(signal, stop);
    return () => process.off(signal, stop);
  });
  const client = (deadlineMs: number): DispatchClient =>
    new DispatchClient(config.url, config.credential, options.fetchImpl, {
      signal: life.signal,
      deadlineMs,
      userAgent: options.userAgent,
    });

  try {
    const key = await sessionKey(directory).catch((error: unknown) => {
      say(messageFor(error));
      return undefined;
    });
    if (key === undefined) return USAGE;
    const inbox = new ListenInbox(directory);
    const record = new ListenRecord(directory, clock.now());
    if (record.wasLost) inbox.put(crypto.randomUUID(), RECORD_LOST);

    let refusal: string | undefined;
    const refused = (error: HubTokenRefusedError): void => {
      say(error.message);
      refusal = error.message;
      finish(REFUSED);
    };

    const wordsOfGap = (gap: SessionMailPageGap, followsSlept = false): string => {
      if (gap.kind === "went_to" || gap.kind === "went_back") return gapWords(gap, session);
      const reader = { sessionId: session, topics: [...record.topics()], replacesOthers: false };
      return lossWords(gap.session, [{ start: startOf(gap, undefined), followsSlept }], reader);
    };

    const taken = async (
      { delivery }: RenderInboundResult & Required<Pick<RenderInboundResult, "delivery">>,
      render: (whole?: WholeBody) => RenderInboundResult,
      writtenAt: number
    ): Promise<string | undefined> => {
      const { attempt, id, resource } = delivery;
      const actor = { id: session, kind: "session" } as const;
      const dispatch = client(USER_TURN_ACCEPT_TIMEOUT_MS[resource]);
      try {
        const answer =
          resource === "comment"
            ? await dispatch.acceptCommentDelivery(id, attempt, { actor })
            : await dispatch.acceptMessageDelivery(id, attempt, { actor });
        return answer.withdrawn_at == null ? render({ body: answer.body }).content : undefined;
      } catch (error) {
        const answer = error instanceof DispatchWriteUnsettledError ? error.last : error;
        if (answer instanceof DispatchServiceError) {
          if (answer.code === "ACCEPT_WITHDRAWN") return undefined;
          const end = answer.status === 401 ? endOfAgentToken(answer.code) : undefined;
          if (end !== undefined) throw end;
        }
        say(`Dispatch did not confirm message ${id}: ${messageFor(error)}`);
        return `${notTakenWords(writtenAt)}\n\n${render().content}`;
      }
    };

    const cardOf = async ({ envelope, from, mail }: Message): Promise<string | undefined> => {
      const raw = JSON.stringify(envelope);
      const subject = "origin_subject" in mail ? mail.origin_subject : undefined;
      const render = (whole?: WholeBody) =>
        renderInbound(raw, from ?? session, subject, whole, { namesRoleProject: true });
      const rendered = render();
      if (rendered.skip) return undefined;
      if (isUserTurnCandidate(rendered)) return await taken(rendered, render, envelope.issued_at);
      const whole = await renderWithWholeBody(rendered, session, async (ms) => client(ms), render);
      return whole.content;
    };

    const textOf = async (item: SessionGiven): Promise<string | undefined> => {
      if (item.kind === "gap") return wordsOfGap(item.gap, item.gap.followsSlept);
      if (item.kind === "unreadable") return unreadableWords(item);
      const text =
        item.ciWithoutText === undefined
          ? await cardOf(item)
          : `${ciEventWords(item.ciWithoutText)} It is from ${inboundTimestamp(item.envelope.issued_at)}.`;
      if (text === undefined) return undefined;
      return [
        ...("origin_subject" in item.mail ? daemonLines(item.mail.origin_subject) : []),
        ...(item.givenAgain ? [GIVEN_AGAIN] : []),
        ...(item.handledElsewhere === "yes" ? [HANDLED_ELSEWHERE] : []),
        ...(item.handledElsewhere === "maybe" ? [MAY_BE_A_REPEAT] : []),
        text,
      ].join("\n\n");
    };

    const isForAnother = (item: SessionGiven): boolean =>
      item.kind === "message" &&
      item.from === undefined &&
      "origin_subject" in item.mail &&
      isOtherSessionsSubject(session, item.mail.origin_subject);

    const take = async (item: SessionGiven): Promise<void> => {
      const key = keyOf(item);
      if (record.isHandled(key)) return item.answer("handled-before");
      if (isForAnother(item)) {
        say(`Message ${key} is for another session, and waits for it.`);
        return item.answer("not-now");
      }
      const text = await textOf(item);
      if (text !== undefined) inbox.put(key, text);
      record.handled(key, clock.now(), mail.status().listConfirmedAt);
      item.answer("handled");
    };

    const saveNews = (news: SessionNews): void => {
      const follows = record.topics();
      const isKnown = new Set(record.leavesOut().map(leavesOutWords));
      const words = [
        ...(news.gap === undefined ? [] : [wordsOfGap(news.gap, news.gap.followsSlept)]),
        ...(news.followsGone ? [FOLLOWS_GONE] : []),
        ...(news.notices ?? []).map((word) => sessionWords(word, false)),
        ...[...news.refused, ...news.takenOff]
          .filter(({ topic }) => follows.has(topic))
          .map((refusal) => refusedWords(refusal)),
        ...(news.list?.leavesOut ?? []).map(leavesOutWords).filter((text) => !isKnown.has(text)),
        ...news.takenOn.map(({ reason, topic }) =>
          reason === "move" ? movedWords([topic]) : takenOnWords(topic)
        ),
      ];
      if (words.length > 0) inbox.put(crypto.randomUUID(), words.join("\n\n"));
      record.news(news);
    };

    const failed = (error: unknown): void => {
      say(`This command stops, because it cannot keep its record: ${messageFor(error)}`);
      finish(REFUSED);
    };
    let taking = Promise.resolve();
    const waiting = new Set<{ readonly project: string | undefined; isPutOff: boolean }>();
    const give = (item: RoleGiven | SessionGiven): void => {
      if ("role" in item) {
        item.answer("not-now");
        return;
      }
      const project =
        item.kind === "message" && "origin_project" in item.mail
          ? item.mail.origin_project
          : undefined;
      const entry = { project, isPutOff: false };
      waiting.add(entry);
      taking = taking
        .then(async () => {
          waiting.delete(entry);
          if (isEnding || entry.isPutOff) item.answer("not-now");
          else await take(item);
        })
        .catch((error: unknown) => {
          if (error instanceof HubTokenRefusedError) refused(error);
          else failed(error);
          item.answer("not-now");
        });
    };

    const tokens = agentHubTokens({
      dispatchUrl: config.url,
      agentToken: config.credential.secret(),
      session,
      key,
      life: life.signal,
      say,
      refused,
      fetchImpl: options.fetchImpl,
      userAgent: options.userAgent,
      now: () => clock.now(),
    });
    const label = machineLabel();
    const instance = crypto.randomUUID();
    const mail = openSessionMail({
      session,
      process: instance,
      signIn: brokerSignIn({
        env: {},
        session,
        tokens,
        servers: { urls: [server], setting: "--server" },
        connectionName: "dispatch-listen",
        warn: say,
        ...(options.dial === undefined ? {} : { dial: options.dial }),
        clock,
      }),
      clock,
      presence: () => ({
        protocol: ENVOY_PRESENCE_PROTOCOL,
        session_id: session,
        client_instance_id: instance,
        instance_missing: false,
        plugin: "dispatch-listen",
        plugin_version: options.version,
        machine_id: machineID(),
        host: machineID(),
        ...(label === undefined ? {} : { machine_label: label }),
        dir: options.cwd,
        title: "",
        capabilities: ["aside"],
      }),
      log: (level, text) => {
        if (level !== "info") say(text);
      },
      start: record.start(options.follow, server),
      host: {
        give,
        tell: () => {},
        tellSession: (notice) => {
          if (notice.kind === "project-gone")
            for (const entry of waiting) entry.isPutOff ||= entry.project === notice.project;
          const words = wordsOf(notice);
          if (words !== undefined) say(words);
        },
        save: async (news) => {
          try {
            saveNews(news);
          } catch (error) {
            failed(error);
            throw error;
          }
        },
        wholeList: async () => record.wholeList(),
      },
    });
    mail.ready.then(
      () => say(`Session ${session} receives its messages from Envoy now.`),
      () => {}
    );
    const code = await ended.promise;
    await taking;
    await mail.close(CLOSE_MS);
    if (refusal !== undefined) record.stoppedFor(refusal);
    return code;
  } finally {
    life.abort(new DOMException("dispatch listen has ended", "AbortError"));
    for (const off of stops) off();
    place.leave();
  }
}

function wordsOf(notice: SessionMailNotice): string | undefined {
  switch (notice.kind) {
    case "last-handled":
    case "project-gone":
    case "receipts-silent":
    case "receipts-answered":
      return undefined;
    case "presence-silent":
      return silentWords(notice.since);
    case "mail-silent":
      return mailSilentWords(notice.since);
    case "presence-answers":
    case "mail-answers":
      return movingWords();
    case "changes-silent":
      return changesSilentWords(notice.since, notice.topics);
    case "changes-answered":
      return changesAnsweredWords(notice.topics);
    default:
      return statusWords(notice);
  }
}
