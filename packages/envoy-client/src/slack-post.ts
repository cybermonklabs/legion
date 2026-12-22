/**
 * The `slack_post` tool's one call posts a new Slack channel message or replies in a thread.
 * It uses Slack's `chat.postMessage` as the Legion Slack app. The bot token is the secrets broker's
 * agent secret `LEGION_SLACK_BOT_TOKEN`, which the broker's own client releases through its exec form,
 * `agent-secrets LEGION_SLACK_BOT_TOKEN --reason … --wait 0s -- bun -e <poster>`: the client asks the
 * broker as this session, and only once the grant is live replaces itself with the poster, the
 * token in the poster's environment alone. The session's process never holds the token. The message
 * travels on the poster's stdin, and the poster prints one line of JSON saying what Slack answered.
 */

import { BlockList, isIP } from "node:net";

/** The broker's agent secret holding the Legion Slack app's bot token (`xoxb-…`). */
export const SLACK_BOT_TOKEN_SECRET = "LEGION_SLACK_BOT_TOKEN";

/** Moves Slack's Web API (`https://slack.com/api`) for a stand-in; read from the session's
 * environment, held to https or a loopback host, and handed to the poster. */
const SLACK_POST_API_URL_VARIABLE = "SLACK_POST_API_URL";

/** How long the poster gives Slack to answer chat.postMessage. */
const SLACK_ANSWER_MS = 10_000;

/** How long the poster's exit gives stdout to take its one line before it exits whatever is still
 * queued, as `exitProcess` (`./process-exit`) does: the poster runs as `bun -e`, which imports
 * nothing of this package, so it ends that way in a copy of its own. The tool reads the line as it
 * comes, so only a reader that takes nothing keeps the poster this long. What stops the poster is
 * the tool's SIGKILL at `POST_TIMEOUT_MS`, and Slack's answer and this flush together leave the
 * rest of it to the broker's grant and Bun's start. */
const POSTER_FLUSH_MS = 5_000;

/** How long the broker request and the post may take together before the tool stops waiting and
 * kills the poster. The poster gives Slack `SLACK_ANSWER_MS` of its own and its stdout
 * `POSTER_FLUSH_MS`. */
const POST_TIMEOUT_MS = 30_000;

/** Slack's own error codes for chat.postMessage, as its reference lists them
 * (https://docs.slack.dev/reference/methods/chat.postMessage, "Errors"). The poster passes one of
 * these on as Slack spelled it, and any other `error` as no code at all: an answer is untrusted
 * text that could carry the token back. */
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

/** The poster runs through `bun -e` after the broker's client replaces itself.
 * Only this process holds the token. It reads the message from stdin and LEGION_SLACK_BOT_TOKEN
 * from its environment. It prints one JSON line to stdout and nothing else.
 * `{ts, channel}` names a posted message, each shaped as Slack's ids are.
 * `{refused}` carries one of Slack's own error codes. `{refused: null}` means any other error.
 * `{unanswered: true}` means Slack did not answer. The message may already be posted.
 * `{invalid}` gives a fixed description of an answer that is not Slack's.
 * No response body crosses. The token is removed from the line before it is written. */
const POSTER = `
const codes = ${JSON.stringify(Object.fromEntries(SLACK_ERROR_CODES.map((code) => [code, true])))};
const token = process.env.LEGION_SLACK_BOT_TOKEN || "";
const out = (value) => {
  let line = JSON.stringify(value);
  if (token !== "") line = line.split(token).join("[redacted]");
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
    out({ invalid: "the poster's environment carries no LEGION_SLACK_BOT_TOKEN" });
    await exit();
  }
  const base = (process.env.SLACK_POST_API_URL || "https://slack.com/api").replace(/\\/+$/, "");
  let status = 0;
  let raw = "";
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
  } catch {
    out({ unanswered: true });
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
  out(sent ? { unanswered: true } : { invalid: "a reply the poster could not read" });
}
await exit();
`;

/** One new message in a Slack channel or a reply in one of its threads. */
export interface SlackReply {
  readonly channel: string;
  readonly threadTs?: string | undefined;
  readonly text: string;
}

/** Where the message was posted, and its ts. */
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
}

const MAY_HAVE_POSTED = "the message may have been posted, and posting it again may post it twice";

/** The secrets client's final line before it execs the poster. Once this has appeared, the poster
 * owns every later stderr byte and a missing answer may follow a Slack post; never describe that
 * as a broker refusal or quote those later bytes. */
const AGENT_SECRETS_INJECTION = `agent-secrets: ${SLACK_BOT_TOKEN_SECRET} from `;

/** A run of a reply that starts like a URL: a scheme, `://`, and everything up to whitespace or a
 * delimiter of Slack's `<url|text>` form. Trailing punctuation is trimmed before it is parsed. The
 * scheme and each host label are bounded, so a long reply is scanned in linear time. */
const URL_CANDIDATE = /(?<![a-z0-9+.-])[a-z][a-z0-9+.-]{0,31}:\/\/[^\s<>|"'`]+/gi;
/** The schemes Slack opens as a link; any other (`dispatch://ACME-12`) is a reference, not one. */
const WEB_SCHEME = /^https?:\/\//i;
/** A host written with no scheme: dotted labels, optionally a trailing dot and a port, not inside
 * a path, an address or another word. A single label counts only before a port (`dispatch:8766`),
 * so a word before a colon (`Dispatch: filed`) is no host. */
const BARE_HOST = /(?<![\w@./:%-])((?:[a-z0-9-]{1,63}\.)*[a-z0-9-]{1,63})\.?(:\d{1,5})?(?![\w-])/gi;
/** An IPv6 literal written with no scheme: in brackets, optionally with a zone and a port. */
const BARE_IPV6 = /(?<![\w@./:%-])\[([0-9a-f:.]{2,45})(?:%[\w.-]{1,32})?\](?::\d{1,5})?/gi;
/** What a sentence puts after a URL, which Slack's link reading leaves off its end. */
const TRAILING_PUNCTUATION = ".,;:!?)]}";

/**
 * How many characters `withoutTrailingPunctuation` has read in this process, so a test holds the
 * trim to the length of the URL it is handed rather than to the time it took. It is a loop and
 * runs no regular expression: the end-anchored `/[.,;:!?)\]}]+$/` it once ran read, from every
 * start in a run of those marks followed by any other character, the rest of the run (about the
 * square of the run), and JavaScriptCore counts no step a regular expression takes.
 */
let trailingCharactersRead = 0;

/** How many characters `withoutTrailingPunctuation` has read in this process. */
export function trailingPunctuationReads(): number {
  return trailingCharactersRead;
}

/** `url` without the run of `TRAILING_PUNCTUATION` it ends in, read once from its end. */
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

/** The addresses only the cluster reaches: unspecified, loopback, private, shared (carrier-grade
 * NAT) and link-local IPv4; and IPv6's unspecified, loopback and IPv4-compatible block (`::/96`),
 * unique-local and link-local. An IPv4-mapped IPv6 address (`::ffff:10.96.12.34`, which the URL
 * parser writes `::ffff:a60:c22`) is checked against the IPv4 ranges. */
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

/**
 * The first link in text that points inside the cluster, as the reply wrote it, or undefined. Each
 * http(s) URL, Slack's `<url|text>` and its HTML-escaped form included, is parsed as written and
 * with its trailing punctuation trimmed, and refused when either host is inside (insideCluster):
 * the URL parser reads the host as a browser would, so a percent-encoded name and IPv4 shorthand
 * (`127.1`, `0x7f000001`) are the address they open. Text with no scheme is judged as written,
 * never re-parsed: an address there is only a four-octet dotted quad or a bracketed IPv6 literal,
 * so a decimal or a version (`10.5`, `0.31.0`) is prose. While DISPATCH_PUBLIC_URL names another
 * host, DISPATCH_URL's host is inside too, whatever form the deployment gave it, and is refused
 * with or without a scheme, a single label before a port included.
 */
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

/** A URL's host, lower-case and without a trailing dot; undefined for no URL or one that does not
 * parse. */
function hostOf(value: string | undefined): string | undefined {
  if (value === undefined || value === "") return undefined;
  try {
    return new URL(value).hostname.toLowerCase().replace(/\.$/, "") || undefined;
  } catch {
    return undefined;
  }
}

/**
 * Whether host is one only the cluster reaches: Dispatch's own in-cluster host (dispatchHost), a
 * Kubernetes Service name (ending `.svc`, a custom cluster domain after `.svc.`, or
 * `.cluster.local`), an IP literal in CLUSTER_ADDRESSES (a ClusterIP among them), and, for a host a
 * URL names, a single label (`dispatch`, `localhost`). A scheme-less single label reaches here only
 * before a port, and is inside only as dispatchHost.
 */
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
 * Posts the message once. Nothing retries it. A message whose answer was lost may already be posted.
 * A message linking an address inside the cluster (linkInsideCluster) is refused before anything
 * is asked. Nobody in Slack can open that address. A broker that has not granted
 * LEGION_SLACK_BOT_TOKEN posts nothing. This includes pending approval, denied, or any other
 * refusal.
 * The error names the state and quotes the client.
 */
export async function postSlackReply(
  reply: SlackReply,
  options: { readonly env?: Record<string, string | undefined>; readonly timeoutMs?: number } = {}
): Promise<SlackPosted> {
  const env = options.env ?? process.env;
  const internal = linkInsideCluster(reply.text, env);
  if (internal !== undefined) {
    throw new Error(
      `the reply links ${internal}, an address inside the cluster nobody in Slack can open; link Dispatch's dashboard instead (dispatch prints it when DISPATCH_PUBLIC_URL is set); nothing was posted`
    );
  }
  const override = env[SLACK_POST_API_URL_VARIABLE];
  if (override !== undefined && override !== "" && !allowedAPIURL(override)) {
    // Its value is not quoted: a URL can carry user info or a token in its query.
    throw new Error(
      `${SLACK_POST_API_URL_VARIABLE} must be an https URL, or http on a loopback host; nothing was posted`
    );
  }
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
  // The reply is the child's stdin as a Blob, which Bun writes itself. The broker's client reads it
  // only once it runs the poster: one that refuses exits without reading it, and Bun drops the
  // closed pipe that leaves, where a write of our own through a pipe would surface it as a stray
  // EPIPE. A reply the poster could not read whole is its own answer.
  const child = Bun.spawn(
    [client, SLACK_BOT_TOKEN_SECRET, "--reason", reason, "--wait", "0s", "--", "bun", "-e", POSTER],
    {
      env,
      stdin: new Blob([
        JSON.stringify({ channel: reply.channel, thread_ts: reply.threadTs, text: reply.text }),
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
  const injectedAt = stderrLines.findIndex((line) => line.startsWith(AGENT_SECRETS_INJECTION));
  // Until the injection line, stderr belongs to agent-secrets and can explain an early refusal.
  // The injection line marks the point after which the poster can run. It might have delivered
  // the reply before it died, and its stderr must never be quoted.
  const beforeInjection =
    injectedAt < 0 ? stderrLines.join(" ") : stderrLines.slice(0, injectedAt).join(" ");
  const line = posterLine(stdout);
  if (line === undefined) {
    const detail = beforeInjection === "" ? "" : ` (${beforeInjection})`;
    if (child.signalCode === "SIGKILL") {
      if (injectedAt < 0) {
        throw new Error(
          `the secrets broker did not release ${SLACK_BOT_TOKEN_SECRET} within ${timeoutMs / 1000} s${detail}; nothing was posted`
        );
      }
      throw new Error(`slack_post got no answer within ${timeoutMs / 1000} s: ${MAY_HAVE_POSTED}`);
    }
    if (injectedAt < 0 && stderrLines.at(-1)?.startsWith("agent-secrets:") === true) {
      if (code === 75) {
        throw new Error(
          `the secrets broker has not granted ${SLACK_BOT_TOKEN_SECRET}: its request is waiting for approval (${beforeInjection}); nothing was posted`
        );
      }
      if (code === 77) {
        throw new Error(
          `the secrets broker denied ${SLACK_BOT_TOKEN_SECRET} (${beforeInjection}); nothing was posted`
        );
      }
      throw new Error(
        `the secrets broker did not release ${SLACK_BOT_TOKEN_SECRET} (${beforeInjection}); nothing was posted`
      );
    }
    // The poster prints a line whatever happens, so a poster with none died before it could.
    // A line before the injection is agent-secrets's alone; quote that diagnostic, never the
    // injection itself or the poster's later stderr.
    throw new Error(
      `slack_post's poster exited ${code} without an answer${detail}: ${MAY_HAVE_POSTED}`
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

/** The poster's last line of stdout, read as its answer; undefined when it printed none. */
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

/** https anywhere, or http on a loopback host, which a stand-in on this machine is. */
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
