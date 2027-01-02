import { constants } from "node:os";
import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/contracts";
import { ENVOY_PRESENCE_PROTOCOL, type SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { agentHubTokens } from "./agent-hub-token";
import {
  isUserTurnCandidate,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
  type WholeBody,
} from "./delivery";
import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import type { ActiveDispatchConfig } from "./dispatch-config";
import { DispatchClient, DispatchServiceError } from "./dispatch-http";
import { messageFor } from "./errors";
import {
  changesAnsweredWords,
  changesSilentWords,
  ciEventWords,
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
import { ListenRecord, sessionKey, takeListenPlace } from "./listen-record";
import { machineID, machineLabel } from "./machine";
import { type NativeClock, systemClock } from "./native/clock";
import type { RoleGiven, SessionGiven, SessionMailNotice, SessionNews } from "./native/host";
import { brokerSignIn, openSessionMail } from "./native/mail-open";

const QUIET_MS = 300;
const COLLECT_AT_MOST_MS = 5_000;
const CLOSE_MS = 5_000;
const SIGNALS = ["SIGINT", "SIGTERM", "SIGHUP"] as const;

export interface ListenOptions {
  readonly server: string;
  readonly follow: readonly string[];
  readonly untilMessage: boolean;
  readonly session: string;
  /** The session's state directory. */
  readonly directory: string;
  readonly config: Pick<ActiveDispatchConfig, "url" | "credential">;
  readonly cwd: string;
  readonly version: string;
  readonly userAgent?: string | undefined;
  readonly fetchImpl: typeof fetch;
  /** Takes what the agent has to read. */
  readonly print: (text: string) => void;
  /** Takes what the command says of itself. */
  readonly say: (text: string) => void;
  readonly dial?: (options: ConnectionOptions) => Promise<NatsConnection>;
  readonly clock?: NativeClock;
}

type Message = Extract<SessionGiven, { readonly kind: "message" }>;

const RECORD_LOST =
  "The record of what this session has received was lost. A message that you have read can come again.";
const NOT_TAKEN =
  "Dispatch did not confirm this message as new input, so it can be old. Read it, and ask its writer before you act on it.";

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

/** Receives the session's messages until a signal, a refusal for good or, where asked, a message. */
export async function listen(options: ListenOptions): Promise<number> {
  const { config, directory, session, untilMessage } = options;
  const { clock = systemClock } = options;
  const place = takeListenPlace(directory);
  if ("pid" in place) {
    options.say(
      `This session has a dispatch listen already, in process ${place.pid}. If that process is another program, delete ${place.path}.`
    );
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

  let collectingSince: number | undefined;
  let quiet: ReturnType<typeof setTimeout> | undefined;
  const print = (text: string): void => {
    options.print(`${text}\n`);
    collectingSince ??= performance.now();
  };
  const stopOnceQuiet = (): void => {
    if (!untilMessage || collectingSince === undefined) return;
    clearTimeout(quiet);
    const left = collectingSince + COLLECT_AT_MOST_MS - performance.now();
    quiet = setTimeout(() => finish(OK), Math.max(0, Math.min(QUIET_MS, left)));
  };

  try {
    const record = new ListenRecord(directory, clock.now());
    if (record.wasLost) print(RECORD_LOST);

    const wordsOfGap = (gap: SessionMailPageGap, followsSlept = false): string => {
      if (gap.kind === "went_to" || gap.kind === "went_back") return gapWords(gap, session);
      const reader = { sessionId: session, topics: [...record.topics()], replacesOthers: false };
      return lossWords(gap.session, [{ start: startOf(gap, undefined), followsSlept }], reader);
    };

    const taken = async (
      { delivery }: RenderInboundResult & Required<Pick<RenderInboundResult, "delivery">>,
      render: (whole?: WholeBody) => RenderInboundResult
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
        if (error instanceof DispatchServiceError && error.code === "ACCEPT_WITHDRAWN")
          return undefined;
        say(`Dispatch did not confirm message ${id}: ${messageFor(error)}`);
        return `${NOT_TAKEN}\n\n${render().content}`;
      }
    };

    const cardOf = async ({ envelope, from, mail }: Message): Promise<string | undefined> => {
      const raw = JSON.stringify(envelope);
      const subject = "origin_subject" in mail ? mail.origin_subject : undefined;
      const render = (whole?: WholeBody) =>
        renderInbound(raw, from ?? session, subject, whole, { namesRoleProject: true });
      const rendered = render();
      if (rendered.skip) return undefined;
      if (isUserTurnCandidate(rendered)) return await taken(rendered, render);
      const whole = await renderWithWholeBody(rendered, session, async (ms) => client(ms), render);
      return whole.content;
    };

    const textOf = async (item: SessionGiven): Promise<string | undefined> => {
      if (item.kind === "gap") return wordsOfGap(item.gap, item.gap.followsSlept);
      if (item.kind === "unreadable") return unreadableWords(item);
      const text =
        item.ciWithoutText === undefined ? await cardOf(item) : ciEventWords(item.ciWithoutText);
      if (text === undefined) return undefined;
      return [
        ...(item.givenAgain ? [GIVEN_AGAIN] : []),
        ...(item.handledElsewhere === "yes" ? [HANDLED_ELSEWHERE] : []),
        text,
      ].join("\n\n");
    };

    const show = async (item: RoleGiven | SessionGiven): Promise<void> => {
      if (isEnding || "role" in item) return item.answer("not-now");
      const key = keyOf(item);
      if (record.isHandled(key)) return item.answer("handled-before");
      const text = await textOf(item);
      if (isEnding) return item.answer("not-now");
      if (text !== undefined) print(text);
      record.handled(key, clock.now(), mail.status().listConfirmedAt);
      item.answer("handled");
      stopOnceQuiet();
    };

    const saveNews = (news: SessionNews): void => {
      const followed = record.topics();
      record.news(news);
      if (news.gap !== undefined) print(wordsOfGap(news.gap, news.gap.followsSlept));
      if (news.followsGone) print(FOLLOWS_GONE);
      for (const word of news.notices ?? []) print(sessionWords(word, false));
      stopOnceQuiet();
      for (const refusal of [...news.refused, ...news.takenOff])
        if (followed.has(refusal.topic)) say(refusedWords(refusal));
      for (const left of news.list?.leavesOut ?? []) say(leavesOutWords(left));
      for (const { reason, topic } of news.takenOn)
        say(reason === "move" ? movedWords([topic]) : takenOnWords(topic));
    };

    const failed = (error: unknown): void => {
      say(`This command stops, because it cannot keep its record: ${messageFor(error)}`);
      finish(REFUSED);
    };
    let showing = Promise.resolve();

    const tokens = agentHubTokens({
      dispatchUrl: config.url,
      agentToken: config.credential.secret(),
      session,
      key: await sessionKey(directory),
      life: life.signal,
      say,
      refused: (error) => {
        say(error.message);
        finish(REFUSED);
      },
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
        servers: { urls: [options.server], setting: "--server" },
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
      start: record.start(options.follow),
      host: {
        give: (item) => {
          showing = showing
            .then(() => show(item))
            .catch((error: unknown) => {
              failed(error);
              item.answer("not-now");
            });
        },
        tell: () => {},
        tellSession: (notice) => {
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
    await showing;
    await mail.close(CLOSE_MS);
    return code;
  } finally {
    clearTimeout(quiet);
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
