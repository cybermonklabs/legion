import { BlockList, isIP } from "node:net";

const SLACK_POST_SECRET_NAME_VARIABLE = "SLACK_POST_SECRET_NAME";
const BROKER_SECRET_NAME = /^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$/;

const SLACK_POST_API_URL_VARIABLE = "SLACK_POST_API_URL";
const SLACK_API_URL = "https://slack.com/api";

const POSTER_TOKEN_VARIABLE = "SLACK_POST_BOT_TOKEN";

const SLACK_ANSWER_MS = 10_000;

const POSTER_FLUSH_MS = 5_000;

const POST_TIMEOUT_MS = 30_000;

const SLACK_CHANNEL_ID = /^C[A-Z0-9]+$/;
const SLACK_GROUP_ID = /^G[A-Z0-9]+$/;
const SLACK_DIRECT_MESSAGE_ID = /^D[A-Z0-9]+$/;
const SLACK_PERSON_ID = /^[UW][A-Z0-9]+$/;

const CHANNELS_ONLY =
  "Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message";

const SLACK_ERROR_CODES = [
  "access_denied",
  "accesslimited",
  "account_inactive",
  "agent_prompt_display_not_allowed",
  "app_access_restricted",
  "as_user_not_supported",
  "attachment_payload_limit_exceeded",
  "cannot_reply_to_message",
  "channel_not_found",
  "deprecated_endpoint",
  "draft_already_deleted",
  "draft_already_sent",
  "draft_has_conflict",
  "draft_not_found",
  "duplicate_channel_not_found",
  "duplicate_message_not_found",
  "ekm_access_denied",
  "enterprise_is_restricted",
  "fatal_error",
  "internal_error",
  "invalid_arg_name",
  "invalid_arguments",
  "invalid_array_arg",
  "invalid_auth",
  "invalid_blocks",
  "invalid_blocks_format",
  "invalid_charset",
  "invalid_form_data",
  "invalid_metadata_format",
  "invalid_metadata_schema",
  "invalid_post_type",
  "is_archived",
  "markdown_text_conflict",
  "message_limit_exceeded",
  "messages_tab_disabled",
  "metadata_must_be_sent_from_app",
  "metadata_too_large",
  "method_deprecated",
  "missing_file_data",
  "missing_post_type",
  "missing_scope",
  "msg_blocks_too_long",
  "no_permission",
  "no_text",
  "not_allowed_token_type",
  "not_authed",
  "not_in_channel",
  "org_login_required",
  "rate_limited",
  "ratelimited",
  "request_timeout",
  "restricted_action",
  "restricted_action_non_threadable_channel",
  "restricted_action_read_only_channel",
  "restricted_action_thread_locked",
  "restricted_action_thread_only_channel",
  "send_on_behalf_not_allowed",
  "service_unavailable",
  "slack_connect_canvas_sharing_blocked",
  "slack_connect_file_link_sharing_blocked",
  "slack_connect_lists_sharing_blocked",
  "team_access_not_granted",
  "team_added_to_org",
  "team_not_found",
  "token_expired",
  "token_revoked",
  "too_many_attachments",
  "too_many_contact_cards",
  "two_factor_setup_required",
];

function poster(secretName: string): string {
  return `
const codes = ${JSON.stringify(Object.fromEntries(SLACK_ERROR_CODES.map((code) => [code, true])))};
const token = process.env.${POSTER_TOKEN_VARIABLE} || "";
const trimmed = token.trim();
const pieceLen = Math.min(8, trimmed.length);
const pieces = [];
if (pieceLen > 0) {
  const seen = new Set();
  for (let i = 0; i + pieceLen <= trimmed.length; i++) {
    const p = trimmed.slice(i, i + pieceLen);
    if (!seen.has(p)) { seen.add(p); pieces.push(p); }
  }
}
function mask(text) {
  if (pieces.length === 0) return text;
  const covered = new Uint8Array(text.length);
  for (const piece of pieces) {
    let at = text.indexOf(piece);
    while (at !== -1) {
      covered.fill(1, at, at + pieceLen);
      at = text.indexOf(piece, at + 1);
    }
  }
  let result = "";
  let kept = 0;
  for (let start = covered.indexOf(1); start !== -1; start = covered.indexOf(1, kept)) {
    result += text.slice(kept, start) + "[redacted]";
    const end = covered.indexOf(0, start);
    kept = end === -1 ? text.length : end;
  }
  return result + text.slice(kept);
}
const out = (value) => {
  const line = mask(JSON.stringify(value));
  process.stdout.write(line + "\\n");
};
const exit = async () => {
  const flushed = Promise.withResolvers();
  if (process.stdout.destroyed || process.stdout.writableFinished) {
    flushed.resolve();
  } else {
    process.stdout.once("error", () => flushed.resolve());
    process.stdout.end(() => flushed.resolve());
  }
  await Promise.race([flushed.promise, Bun.sleep(${POSTER_FLUSH_MS})]);
  process.exit(0);
};
let sent = false;
try {
  const input = JSON.parse(await Bun.stdin.text());
  if (token === "") {
    out({ unsent: ${JSON.stringify(`the poster's environment carries no ${POSTER_TOKEN_VARIABLE}, the token of ${secretName}`)} });
    await exit();
  }
  const base = String(input.api).replace(/\\/+$/, "");
  const read = await (async () => {
    try {
      const response = await fetch(base + "/conversations.info?channel=" + encodeURIComponent(input.channel), {
        headers: { Authorization: "Bearer " + token },
        signal: AbortSignal.timeout(${SLACK_ANSWER_MS}),
      });
      return { status: response.status, headers: response.headers, raw: await response.text() };
    } catch {
      return undefined;
    }
  })();
  if (read === undefined) {
    out({ unread: "Slack did not answer" });
    await exit();
  }
  const limited = read.status === 403 && read.headers.get("Cipher-Proxy-Code") === "CHANNEL_NOT_ALLOWED" &&
    read.headers.get("Cipher-Proxy-Forwarded") === "false";
  if (!limited) {
    let info;
    try {
      info = JSON.parse(read.raw);
    } catch {}
    if (!info || typeof info !== "object" || typeof info.ok !== "boolean") {
      out({ unread: "HTTP " + Number(read.status) + " with a body that is not Slack's JSON" });
      await exit();
    }
    if (!info.ok) {
      out({ unread: typeof info.error === "string" && Object.hasOwn(codes, info.error) ? info.error : "an error code slack_post does not pass on" });
      await exit();
    }
    const conversation = info.channel;
    if (!conversation || typeof conversation !== "object" || typeof conversation.is_im !== "boolean" || typeof conversation.is_mpim !== "boolean") {
      out({ unread: "an answer that does not say whether the conversation is a direct message" });
      await exit();
    }
    if (conversation.is_im || conversation.is_mpim) {
      out({ direct: conversation.is_mpim ? "mpim" : "im" });
      await exit();
    }
  }
  let status = 0;
  let raw = "";
  let airlock = null;
  try {
    sent = true;
    const response = await fetch(base + "/chat.postMessage", {
      method: "POST",
      headers: { Authorization: "Bearer " + token, "Content-Type": "application/json; charset=utf-8" },
      body: JSON.stringify({ channel: input.channel, thread_ts: input.thread_ts, text: input.text }),
      signal: AbortSignal.timeout(${SLACK_ANSWER_MS}),
    });
    status = response.status;
    raw = await response.text();
    const code = response.headers.get("Cipher-Proxy-Code");
    if (code !== null && /^[A-Z_]{1,64}$/.test(code) && response.headers.get("Cipher-Proxy-Forwarded") === "false") {
      airlock = code;
    }
  } catch {
    out({ unanswered: true });
    await exit();
  }
  if (airlock !== null) {
    const masked = mask(raw);
    const firstLine = masked.trim().split("\\n")[0];
    let end = Math.min(firstLine.length, 600);
    if (end > 0 && end < firstLine.length) {
      const last = firstLine.charCodeAt(end - 1);
      if (last >= 0xD800 && last <= 0xDBFF) end--;
    }
    out({ airlock, said: firstLine.slice(0, end) });
    await exit();
  }
  let answer;
  try {
    answer = JSON.parse(raw);
  } catch {}
  if (!answer || typeof answer !== "object" || typeof answer.ok !== "boolean") {
    out({ invalid: "HTTP " + Number(status) + " with a body that is not Slack's JSON" });
  } else if (!answer.ok) {
    out({ refused: typeof answer.error === "string" && Object.hasOwn(codes, answer.error) ? answer.error : null });
  } else if (
    typeof answer.ts !== "string" || !/^[0-9]{1,12}\\.[0-9]{1,8}$/.test(answer.ts) ||
    (answer.channel !== undefined && (typeof answer.channel !== "string" || !/^[CDG][A-Z0-9]{1,30}$/.test(answer.channel)))
  ) {
    out({ invalid: "ok with a ts or channel that is not Slack's" });
  } else {
    out({ ts: answer.ts, channel: answer.channel === undefined ? input.channel : answer.channel });
  }
} catch {
  out(sent ? { unanswered: true } : { unsent: "the poster could not read the reply to post" });
}
await exit();
`;
}

export interface SlackReply {
  readonly channel: string;
  readonly threadTs?: string | undefined;
  readonly text: string;
}

export interface SlackPosted {
  readonly channel: string;
  readonly threadTs?: string;
  readonly ts: string;
}

interface PosterLine {
  readonly ts?: string;
  readonly channel?: string;
  readonly refused?: string | null;
  readonly unanswered?: true;
  readonly invalid?: string;
  readonly unsent?: string;
  readonly direct?: "im" | "mpim";
  readonly unread?: string;
  readonly airlock?: string;
  readonly said?: string;
}

const MAY_HAVE_POSTED = "the message may have been posted, and posting it again may post it twice";

const URL_CANDIDATE = /(?<![a-z0-9+.-])[a-z][a-z0-9+.-]{0,31}:\/\/[^\s<>|"'`]+/gi;
const WEB_SCHEME = /^https?:\/\//i;
const BARE_HOST = /(?<![\w@./:%-])((?:[a-z0-9-]{1,63}\.)*[a-z0-9-]{1,63})\.?(:\d{1,5})?(?![\w-])/gi;
const BARE_IPV6 = /(?<![\w@./:%-])\[([0-9a-f:.]{2,45})(?:%[\w.-]{1,32})?\](?::\d{1,5})?/gi;
const TRAILING_PUNCTUATION = ".,;:!?)]}";

let trailingCharactersRead = 0;

export function trailingPunctuationReads(): number {
  return trailingCharactersRead;
}

function withoutTrailingPunctuation(url: string): string {
  let end = url.length;
  let read = 0;
  for (; end > 0; end--) {
    read++;
    if (!TRAILING_PUNCTUATION.includes(url.charAt(end - 1))) break;
  }
  trailingCharactersRead += read;
  return url.slice(0, end);
}

const CLUSTER_ADDRESSES = new BlockList();
for (const [network, prefix] of [
  ["0.0.0.0", 8],
  ["10.0.0.0", 8],
  ["100.64.0.0", 10],
  ["127.0.0.0", 8],
  ["169.254.0.0", 16],
  ["172.16.0.0", 12],
  ["192.168.0.0", 16],
] as const) {
  CLUSTER_ADDRESSES.addSubnet(network, prefix, "ipv4");
}
for (const [network, prefix] of [
  ["::", 96],
  ["fc00::", 7],
  ["fe80::", 10],
] as const) {
  CLUSTER_ADDRESSES.addSubnet(network, prefix, "ipv6");
}

function linkInsideCluster(
  text: string,
  env: Record<string, string | undefined>
): string | undefined {
  const { DISPATCH_URL: apiUrl, DISPATCH_PUBLIC_URL: publicUrl } = env;
  const apiHost = hostOf(apiUrl);
  const publicHost = hostOf(publicUrl);
  const dispatchHost =
    apiHost !== undefined && publicHost !== undefined && apiHost !== publicHost
      ? apiHost
      : undefined;
  const decoded = text.replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");
  for (const match of decoded.matchAll(URL_CANDIDATE)) {
    if (!WEB_SCHEME.test(match[0])) continue;
    for (const written of new Set([match[0], withoutTrailingPunctuation(match[0])])) {
      const host = hostOf(written);
      if (host !== undefined && insideCluster(host, dispatchHost, true)) return written;
    }
  }
  const prose = decoded.replace(URL_CANDIDATE, (url) => " ".repeat(url.length));
  for (const match of prose.matchAll(BARE_IPV6)) {
    if (insideCluster(`[${match[1]}]`, dispatchHost, false)) return match[0];
  }
  for (const match of prose.matchAll(BARE_HOST)) {
    const host = (match[1] ?? "").toLowerCase();
    if (!host.includes(".") && match[2] === undefined) continue;
    if (insideCluster(host, dispatchHost, false)) return match[0];
  }
  return undefined;
}

function hostOf(value: string | undefined): string | undefined {
  if (value === undefined || value === "") return undefined;
  try {
    return new URL(value).hostname.toLowerCase().replace(/\.$/, "") || undefined;
  } catch {
    return undefined;
  }
}

function insideCluster(host: string, dispatchHost: string | undefined, fromUrl: boolean): boolean {
  if (host === dispatchHost) return true;
  if (host.endsWith(".svc") || host.includes(".svc.") || host.endsWith(".cluster.local"))
    return true;
  const address = host.startsWith("[") ? host.slice(1, -1) : host;
  const family = isIP(address);
  if (family !== 0) return CLUSTER_ADDRESSES.check(address, family === 4 ? "ipv4" : "ipv6");
  return fromUrl && !host.includes(".");
}

/**
 * Posts `reply` to Slack with the bot token in the secrets broker secret that
 * `SLACK_POST_SECRET_NAME` names. The broker's client, `agent-secrets`, releases the token to the
 * one process that calls Slack, never to the session, and puts it in that process's
 * `SLACK_POST_BOT_TOKEN` (its `NAME=VARIABLE` form), so a secret named as another variable the
 * process reads cannot replace that variable. When `SLACK_POST_SECRET_NAME` is unset, empty or not
 * an uppercase broker secret name, it asks the broker nothing and throws an error that says
 * nothing was posted.
 */
export async function postSlackReply(
  reply: SlackReply,
  options: { readonly env?: Record<string, string | undefined>; readonly timeoutMs?: number } = {}
): Promise<SlackPosted> {
  const notChannel = notAChannel(reply.channel);
  if (notChannel !== undefined) throw new Error(notChannel);
  const env = options.env ?? process.env;
  const internal = linkInsideCluster(reply.text, env);
  if (internal !== undefined) {
    throw new Error(
      `the reply links ${internal}, an address inside the cluster nobody in Slack can open; link Dispatch's dashboard instead (dispatch prints it when DISPATCH_PUBLIC_URL is set); nothing was posted`
    );
  }
  const secretName = env[SLACK_POST_SECRET_NAME_VARIABLE];
  if (secretName === undefined || secretName === "") {
    throw new Error(
      `${SLACK_POST_SECRET_NAME_VARIABLE} is unset or empty: slack_post posts with the secrets broker's Slack bot token that this variable names, and this session's deployment named none; post with the Slack tool your deployment's instructions name; nothing was posted`
    );
  }
  if (!BROKER_SECRET_NAME.test(secretName)) {
    throw new Error(
      `${SLACK_POST_SECRET_NAME_VARIABLE} must name a secrets broker secret, in capital letters and digits joined by single underscores, such as ACME_SLACK_BOT_TOKEN; its value is not quoted here, in case it holds a token; post with the Slack tool your deployment's instructions name; nothing was posted`
    );
  }
  const override = env[SLACK_POST_API_URL_VARIABLE];
  if (override !== undefined && override !== "" && !allowedAPIURL(override)) {
    throw new Error(
      `${SLACK_POST_API_URL_VARIABLE} must be an https URL, or http on a loopback host; nothing was posted`
    );
  }
  const api = override === undefined || override === "" ? SLACK_API_URL : override;
  const { PATH: searchPath = "" } = env;
  const client = Bun.which("agent-secrets", { PATH: searchPath });
  if (client === null) {
    throw new Error(
      "agent-secrets is not on PATH: slack_post takes the bot token from the secrets broker, which this session is not enrolled with; nothing was posted"
    );
  }
  const reason =
    reply.threadTs === undefined
      ? `slack_post: new message in Slack channel ${reply.channel}`
      : `slack_post: reply in Slack channel ${reply.channel}, thread ${reply.threadTs}`;
  // arch: sends id=agent-slack-post in="Agents (their plugins and worker shim)" to="Slack" via="HTTP or HTTPS Slack Web API" crosses="Slack channel posts and replies sent by the agent’s posting child" direction="two-way" when="SLACK_POST_SECRET_NAME"
  const child = Bun.spawn(
    [
      client,
      `${secretName}=${POSTER_TOKEN_VARIABLE}`,
      "--reason",
      reason,
      "--wait",
      "0s",
      "--",
      "bun",
      "-e",
      poster(secretName),
    ],
    {
      env,
      stdin: new Blob([
        JSON.stringify({
          api,
          channel: reply.channel,
          thread_ts: reply.threadTs,
          text: reply.text,
        }),
      ]),
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const timeoutMs = options.timeoutMs ?? POST_TIMEOUT_MS;
  const timer = setTimeout(() => child.kill("SIGKILL"), timeoutMs);
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]).finally(() => clearTimeout(timer));
  const stderrLines = stderr.trim().split("\n").filter(Boolean);
  const injection = `agent-secrets: ${secretName} from `;
  const injectedAt = stderrLines.findIndex((line) => line.startsWith(injection));
  const beforeInjection =
    injectedAt < 0 ? stderrLines.join(" ") : stderrLines.slice(0, injectedAt).join(" ");
  const line = posterLine(stdout);
  if (line === undefined) {
    const detail = beforeInjection === "" ? "" : ` (${beforeInjection})`;
    if (child.signalCode === "SIGKILL") {
      if (injectedAt < 0) {
        throw new Error(
          `the secrets broker did not release ${secretName} within ${timeoutMs / 1000} s${detail}; nothing was posted`
        );
      }
      throw new Error(`slack_post got no answer within ${timeoutMs / 1000} s: ${MAY_HAVE_POSTED}`);
    }
    if (injectedAt < 0 && stderrLines.at(-1)?.startsWith("agent-secrets:") === true) {
      if (code === 75) {
        throw new Error(
          `the secrets broker has not granted ${secretName}: its request is waiting for approval (${beforeInjection}); nothing was posted`
        );
      }
      if (code === 77) {
        throw new Error(
          `the secrets broker denied ${secretName} (${beforeInjection}); nothing was posted`
        );
      }
      throw new Error(
        `the secrets broker did not release ${secretName} (${beforeInjection}); nothing was posted`
      );
    }
    throw new Error(
      `slack_post's poster exited ${code} without an answer${detail}: ${MAY_HAVE_POSTED}`
    );
  }
  if (line.unsent !== undefined) {
    throw new Error(`slack_post's poster did not call Slack: ${line.unsent}; nothing was posted`);
  }
  if (line.direct !== undefined) {
    throw new Error(
      `Slack says ${reply.channel} is a ${line.direct === "mpim" ? "group direct message" : "direct message"}: ${CHANNELS_ONLY}; nothing was posted`
    );
  }
  if (line.unread !== undefined) {
    throw new Error(
      `slack_post could not read from Slack's conversations.info whether ${reply.channel} is a channel (${line.unread}), and posts only to a conversation it read as one; nothing was posted`
    );
  }
  if (line.airlock !== undefined) {
    throw new Error(
      `the secrets broker's airlock refused chat.postMessage (${line.airlock}: ${line.said ?? ""}); nothing was posted`
    );
  }
  if (line.refused === null) {
    throw new Error(
      "Slack refused chat.postMessage with an error code slack_post does not pass on"
    );
  }
  if (line.refused !== undefined)
    throw new Error(`Slack refused chat.postMessage: ${line.refused}`);
  if (line.unanswered !== undefined) {
    throw new Error(`Slack did not answer chat.postMessage: ${MAY_HAVE_POSTED}`);
  }
  if (line.ts === undefined) {
    throw new Error(`chat.postMessage answered ${line.invalid ?? "nothing"}: ${MAY_HAVE_POSTED}`);
  }
  return {
    channel: line.channel ?? reply.channel,
    ...(reply.threadTs === undefined ? {} : { threadTs: reply.threadTs }),
    ts: line.ts,
  };
}

function notAChannel(channel: string): string | undefined {
  if (SLACK_CHANNEL_ID.test(channel)) return undefined;
  const quoted = JSON.stringify(channel);
  const what = SLACK_DIRECT_MESSAGE_ID.test(channel)
    ? `${quoted} is a direct message conversation`
    : SLACK_PERSON_ID.test(channel)
      ? `${quoted} is a person, and Slack delivers a post to a person as a direct message`
      : SLACK_GROUP_ID.test(channel)
        ? `${quoted} starts with G, which Slack gives a group direct message`
        : `${quoted} is not a Slack channel id`;
  return `${what}: ${CHANNELS_ONLY}. Name a channel by its id, which starts with C (a mention's channel_id); nothing was posted`;
}

function posterLine(stdout: string): PosterLine | undefined {
  const last = stdout.trim().split("\n").at(-1);
  if (last === undefined || last === "") return undefined;
  try {
    const parsed: unknown = JSON.parse(last);
    return typeof parsed === "object" && parsed !== null ? (parsed as PosterLine) : undefined;
  } catch {
    return undefined;
  }
}

function allowedAPIURL(value: string): boolean {
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return false;
  }
  if (url.protocol === "https:") return true;
  return url.protocol === "http:" && ["127.0.0.1", "localhost", "[::1]"].includes(url.hostname);
}
