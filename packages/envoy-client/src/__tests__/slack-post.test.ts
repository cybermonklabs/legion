import { afterEach, describe, expect, test } from "bun:test";
import { chmodSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { postSlackReply, trailingPunctuationReads } from "../slack-post";

const FAKE_AGENT_SECRETS = `#!/bin/sh
{ printf '%s\\n' "$@"; echo '<end of call>'; } >> "$FAKE_ARGS"
name=\${1%%=*}
variable=\${1#*=}
case "$FAKE_BROKER" in
  retry-*)
    echo '2026/12/21 11:36:20 WARN retrying after HTTP 503 POLICY_STALE operation="request a grant" retry=1 wait=1s' >&2 ;;
esac
case "$FAKE_BROKER" in
  pending|retry-pending)
    echo "agent-secrets: request req-1 is waiting for approval; waiting up to 0s" >&2
    echo "agent-secrets: request req-1 is still waiting for approval; nothing was run. Check it with: agent-secrets status req-1" >&2
    exit 75 ;;
  retry-refused)
    echo "agent-secrets: policy behind (POLICY_STALE); asked the broker AGENT_SECRETS_URL names (memory)" >&2
    exit 1 ;;
  retry-timeout)
    exec sleep 60 ;;
  denied)
    echo "agent-secrets: request req-1 was denied" >&2
    exit 77 ;;
  unenrolled)
    echo "agent-secrets: AGENT_SECRETS_URL is required" >&2
    exit 2 ;;
esac
while [ "$1" != "--" ]; do shift; done
shift
echo "agent-secrets: $name from the broker AGENT_SECRETS_URL names (GCP Secret Manager)" >&2
if [ "$FAKE_BROKER" = timeout-after-inject ]; then
  exec sleep 60
fi
if [ "$FAKE_BROKER" = crash-after-inject ]; then
  echo "the poster's private stderr" >&2
  exit 1
fi
if [ "$FAKE_BROKER" = wrong-variable ]; then
  exec env -u "$name" "OTHER_SECRET=xoxb-granted" "$@"
fi
if [ "$FAKE_BROKER" = no-reply ]; then
  exec env -u "$name" "$variable=xoxb-granted" "$@" < /dev/null
fi
if [ "$FAKE_BROKER" = trailing-space ]; then
  exec env -u "$name" "$variable=xoxb-granted " "$@"
fi
exec env -u "$name" "$variable=xoxb-granted" "$@"
`;

interface SlackCall {
  readonly path: string;
  readonly authorization: string | null;
  readonly body: unknown;
}

const makeDirectory = temporaryDirectories("slack-post");
const cleanups: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup();
});

interface SlackRead {
  readonly authorization: string | null;
  readonly channel: string | null;
}

const CHANNEL_INFO = {
  ok: true,
  channel: { id: "C00000000", is_channel: true, is_private: true, is_im: false, is_mpim: false },
};

const INFO_PATH = "/api/conversations.info";

function fakeSlack(
  answer: unknown,
  info: () => Response = () => Response.json(CHANNEL_INFO)
): { readonly url: string; readonly calls: SlackCall[]; readonly reads: SlackRead[] } {
  const calls: SlackCall[] = [];
  const reads: SlackRead[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === INFO_PATH) {
        reads.push({
          authorization: request.headers.get("authorization"),
          channel: url.searchParams.get("channel"),
        });
        return info();
      }
      calls.push({
        path: url.pathname,
        authorization: request.headers.get("authorization"),
        body: await request.json(),
      });
      return Response.json(answer);
    },
  });
  cleanups.push(() => server.stop(true));
  return { url: `http://127.0.0.1:${server.port}/api`, calls, reads };
}

function reflectingSlack(
  answer: (authorization: string) => Response,
  info: (authorization: string) => Response = () => Response.json(CHANNEL_INFO)
): {
  readonly url: string;
  readonly posts: () => number;
} {
  let posts = 0;
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const authorization = request.headers.get("authorization") ?? "";
      if (new URL(request.url).pathname === INFO_PATH) return info(authorization);
      posts += 1;
      return answer(authorization);
    },
  });
  cleanups.push(() => server.stop(true));
  return { url: `http://127.0.0.1:${server.port}/api`, posts: () => posts };
}

function cutPostSlack(): string {
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request, served) {
      if (new URL(request.url).pathname === INFO_PATH) return Response.json(CHANNEL_INFO);
      served.stop(true);
      return new Promise<Response>(() => {});
    },
  });
  cleanups.push(() => server.stop(true));
  return `http://127.0.0.1:${server.port}/api`;
}

async function outcome(env: Record<string, string>, timeoutMs?: number): Promise<string> {
  const options = { env, ...(timeoutMs === undefined ? {} : { timeoutMs }) };
  try {
    return JSON.stringify(await postSlackReply(reply, options));
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

const SECRET = "ACME_SLACK_BOT_TOKEN";

function brokerEnvironment(mode: string, slackURL: string, secretName: string | null = SECRET) {
  const dir = makeDirectory();
  const client = path.join(dir, "agent-secrets");
  writeFileSync(client, FAKE_AGENT_SECRETS);
  chmodSync(client, 0o755);
  const args = path.join(dir, "args");
  const env: Record<string, string> = {
    PATH: `${dir}${path.delimiter}${process.env["PATH"] ?? ""}`,
    FAKE_ARGS: args,
    FAKE_BROKER: mode,
    SLACK_POST_API_URL: slackURL,
  };
  if (secretName !== null) env["SLACK_POST_SECRET_NAME"] = secretName;
  return { args, env };
}

function brokerCalls(args: string): string[][] {
  return readFileSync(args, "utf-8")
    .split("<end of call>\n")
    .filter((call) => call !== "")
    .map((call) => call.trimEnd().split("\n"));
}

function brokerArguments(args: string): string[] {
  const calls = brokerCalls(args);
  expect(calls).toHaveLength(1);
  const argv = calls[0] ?? [];
  return argv.slice(0, argv.indexOf("--"));
}

const ASKED = `${SECRET}=SLACK_POST_BOT_TOKEN`;

const reply = { channel: "C00000000", threadTs: "1700000000.000100", text: "Filed as ACME-12." };

describe("postSlackReply", () => {
  test("replies with the token of the secret SLACK_POST_SECRET_NAME names and answers Slack's ts", async () => {
    const slack = fakeSlack({ ok: true, channel: "C00000000", ts: "1700000000.000200" });
    const { env, args } = brokerEnvironment("granted", slack.url);

    const posted = await postSlackReply(reply, { env });

    expect(posted).toEqual({
      channel: "C00000000",
      threadTs: "1700000000.000100",
      ts: "1700000000.000200",
    });
    expect(slack.calls).toEqual([
      {
        path: "/api/chat.postMessage",
        authorization: "Bearer xoxb-granted",
        body: { channel: "C00000000", thread_ts: "1700000000.000100", text: "Filed as ACME-12." },
      },
    ]);
    expect(slack.reads).toEqual([{ authorization: "Bearer xoxb-granted", channel: "C00000000" }]);
    expect(brokerArguments(args)).toEqual([
      ASKED,
      "--reason",
      "slack_post: reply in Slack channel C00000000, thread 1700000000.000100",
      "--wait",
      "0s",
    ]);
    const argv = brokerCalls(args)[0] ?? [];
    expect(argv.slice(argv.indexOf("--") + 1, argv.indexOf("--") + 3)).toEqual(["bun", "-e"]);
  });

  test("posts a new channel message when the call names no thread", async () => {
    const slack = fakeSlack({ ok: true, channel: "C00000000", ts: "1700000000.000200" });
    const { env, args } = brokerEnvironment("granted", slack.url);

    const posted = await postSlackReply(
      { channel: "C00000000", text: "Filed as ACME-12." },
      { env }
    );

    expect(slack.calls).toHaveLength(1);
    const body = slack.calls[0]?.body;
    expect(body).toEqual({ channel: "C00000000", text: "Filed as ACME-12." });
    expect(posted).toStrictEqual({ channel: "C00000000", ts: "1700000000.000200" });
    expect(brokerArguments(args)).toEqual([
      ASKED,
      "--reason",
      "slack_post: new message in Slack channel C00000000",
      "--wait",
      "0s",
    ]);
  });

  describe("asks the broker for the secret SLACK_POST_SECRET_NAME names, and for no other", () => {
    for (const name of [
      "LEGION_SLACK_BOT_TOKEN",
      "OTHER_SLACK_TOKEN",
      "A",
      "X9_Y2",
      "SLACK_POST_API_URL",
      "SLACK_POST_BOT_TOKEN",
    ]) {
      test(name, async () => {
        const slack = fakeSlack({ ok: true, channel: "C00000000", ts: "1700000000.000200" });
        const { env, args } = brokerEnvironment("granted", slack.url, name);

        const posted = await postSlackReply(reply, { env });

        expect(posted.ts).toBe("1700000000.000200");
        expect(slack.calls.map((call) => call.authorization)).toEqual(["Bearer xoxb-granted"]);
        const asked = brokerArguments(args);
        expect(asked[0]).toBe(`${name}=SLACK_POST_BOT_TOKEN`);
        expect(asked.filter((arg) => /^[A-Z][A-Z0-9_]*(=|$)/.test(arg))).toEqual([
          `${name}=SLACK_POST_BOT_TOKEN`,
        ]);
      });
    }

    test("a denied grant names the secret that was asked for", async () => {
      const slack = fakeSlack({ ok: true, ts: "1.2" });
      const { env } = brokerEnvironment("denied", slack.url, "OTHER_SLACK_TOKEN");

      expect(await outcome(env)).toBe(
        "the secrets broker denied OTHER_SLACK_TOKEN (agent-secrets: request req-1 was denied); nothing was posted"
      );
      expect(slack.calls).toEqual([]);
    });
  });

  describe("refuses, asking the broker nothing, when SLACK_POST_SECRET_NAME names no secret", () => {
    const rows: [string, string | null, string][] = [
      ["unset", null, "SLACK_POST_SECRET_NAME is unset or empty"],
      ["empty", "", "SLACK_POST_SECRET_NAME is unset or empty"],
      ["lower case", "acme_slack_bot_token", "SLACK_POST_SECRET_NAME must name"],
      ["a leading digit", "1SLACK_TOKEN", "SLACK_POST_SECRET_NAME must name"],
      ["a leading underscore", "_SLACK_TOKEN", "SLACK_POST_SECRET_NAME must name"],
      ["a trailing underscore", "SLACK_TOKEN_", "SLACK_POST_SECRET_NAME must name"],
      ["a doubled underscore", "SLACK__TOKEN", "SLACK_POST_SECRET_NAME must name"],
      ["a hyphen", "SLACK-TOKEN", "SLACK_POST_SECRET_NAME must name"],
      ["two names", "SLACK_TOKEN OTHER_TOKEN", "SLACK_POST_SECRET_NAME must name"],
      ["a trailing newline", "SLACK_TOKEN\n", "SLACK_POST_SECRET_NAME must name"],
      ["a flag of the broker's client", "--help", "SLACK_POST_SECRET_NAME must name"],
      ["a token in place of a name", "xoxb-1234-abcd", "SLACK_POST_SECRET_NAME must name"],
    ];
    for (const [name, value, want] of rows) {
      test(name, async () => {
        const slack = fakeSlack({ ok: true, ts: "1.2" });
        const { env, args } = brokerEnvironment("granted", slack.url, value);

        const said = await outcome(env);

        expect(said).toContain(want);
        expect(said).toEndWith("; nothing was posted");
        if (value !== null && value !== "") expect(said).not.toContain(value);
        expect(() => readFileSync(args)).toThrow();
        expect(slack.calls).toEqual([]);
      });
    }
  });

  // If this test fails because it is brittle, delete it.
  test("a pending grant posts nothing and names the broker's state", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("pending", slack.url);

    const failure = postSlackReply(reply, { env });

    await expect(failure).rejects.toThrow(
      `the secrets broker has not granted ${SECRET}: its request is waiting for approval`
    );
    await expect(failure).rejects.toThrow("nothing was posted");
    await expect(failure).rejects.toThrow("agent-secrets: request req-1 is still waiting");
    expect(slack.calls).toEqual([]);
  });

  for (const [mode, want, diagnostic] of [
    ["retry-refused", `did not release ${SECRET}`, "agent-secrets: policy behind"],
    ["retry-pending", "its request is waiting for approval", "agent-secrets: request req-1"],
  ] as const) {
    test(`a retry log does not hide the broker's final answer (${mode})`, async () => {
      const slack = fakeSlack({ ok: true, ts: "1.2" });
      const { env } = brokerEnvironment(mode, slack.url);

      const said = await outcome(env);

      expect(said).toContain(want);
      expect(said).toContain(diagnostic);
      expect(said).toContain("nothing was posted");
      expect(said).not.toContain("may have been posted");
      expect(slack.calls).toEqual([]);
    });
  }

  test("a timeout during a broker retry reports that nothing was posted", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("retry-timeout", slack.url);

    const said = await outcome(env, 1_000);

    expect(said).toContain(`did not release ${SECRET} within 1 s`);
    expect(said).toContain("retrying after HTTP 503 POLICY_STALE");
    expect(said).toContain("nothing was posted");
    expect(said).not.toContain("may have been posted");
    expect(slack.calls).toEqual([]);
  });

  test("a timeout after the injection line still reports an unknown outcome", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("timeout-after-inject", slack.url);

    const said = await outcome(env, 1_000);

    expect(said).toContain("the message may have been posted");
    expect(said).not.toContain("nothing was posted");
    expect(said).not.toContain(`agent-secrets: ${SECRET}`);
    expect(slack.calls).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a broker that exits before reading the reply reports its state, not a broken pipe", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("pending", slack.url);

    await expect(postSlackReply({ ...reply, text: "x".repeat(1 << 20) }, { env })).rejects.toThrow(
      `the secrets broker has not granted ${SECRET}: its request is waiting for approval`
    );
    expect(slack.calls).toEqual([]);
  });

  test("a poster whose environment lacks the granted secret says that nothing was posted", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("wrong-variable", slack.url);

    const said = await outcome(env);

    expect(said).toContain(
      `the poster's environment carries no SLACK_POST_BOT_TOKEN, the token of ${SECRET}`
    );
    expect(said).toContain("nothing was posted");
    expect(said).not.toContain("may have been posted");
    expect(slack.calls).toEqual([]);
  });

  test("a poster that cannot read the reply it was given says that nothing was posted", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("no-reply", slack.url);

    const said = await outcome(env);

    expect(said).toBe(
      "slack_post's poster did not call Slack: the poster could not read the reply to post; nothing was posted"
    );
    expect(slack.calls).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("a poster that dies after the injection line may have posted, without quoting its stderr", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("crash-after-inject", slack.url);

    const said = await outcome(env);

    expect(said).toContain(
      "slack_post's poster exited 1 without an answer: the message may have been posted, and posting it again may post it twice"
    );
    expect(said).not.toContain("nothing was posted");
    expect(said).not.toContain(`agent-secrets: ${SECRET}`);
    expect(said).not.toContain("the poster's private stderr");
    expect(slack.calls).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("any other broker failure posts nothing and quotes the client", async () => {
    const slack = fakeSlack({ ok: true, ts: "1.2" });
    const { env } = brokerEnvironment("unenrolled", slack.url);

    await expect(postSlackReply(reply, { env })).rejects.toThrow(
      `the secrets broker did not release ${SECRET} (agent-secrets: AGENT_SECRETS_URL is required); nothing was posted`
    );
    expect(slack.calls).toEqual([]);
  });

  describe("refuses a reply linking an address inside the cluster, asking nothing of the broker", () => {
    const internal = "dispatch.example-ns.svc.cluster.local";
    const rows: [string, string, Record<string, string>?][] = [
      ["an FQDN Service link", `Filed as ACME-12: http://${internal}:8766/issues/ACME-12`],
      ["upper case", `See HTTP://${internal.toUpperCase()}:8766/issues/ACME-12`],
      ["Slack's link form", `Filed as <http://${internal}:8766/issues/ACME-12|ACME-12>`],
      [
        "Slack's link form on a .svc host",
        "Filed as <http://dispatch.example-ns.svc:8766/issues/ACME-12|ACME-12>",
      ],
      ["userinfo", `See http://u:p@${internal}/issues/ACME-12`],
      ["Slack-escaped angle brackets", `See &lt;http://${internal}:8766/issues/ACME-12&gt;`],
      ["a trailing-dot FQDN", `See http://${internal}.:8766/issues/ACME-12`],
      ["a ClusterIP", "See http://10.96.12.34:8766/issues/ACME-12"],
      ["an IPv6 literal", "See http://[fd00:10:96::1234]:8766/issues/ACME-12"],
      ["a loopback address", "See http://127.0.0.1:8766/issues/ACME-12"],
      ["a single-label Service name", "See http://dispatch:8766/issues/ACME-12"],
      [
        "percent-encoded dots",
        "See http://dispatch%2Eexample-ns%2Esvc%2Ecluster%2Elocal:8766/issues/ACME-12",
      ],
      ["a bare origin ending a sentence", `Dispatch is at http://${internal}:8766.`],
      ["a bare origin in parentheses", `Dispatch (http://${internal}:8766) has it.`],
      ["a bare origin before a query", `See http://${internal}:8766?x=1`],
      ["a bare origin before a fragment", `See http://${internal}:8766#top`],
      [
        "a custom cluster domain",
        "See http://dispatch.example-ns.svc.corp.internal/issues/ACME-12",
      ],
      ["a host with no scheme", `See ${internal}:8766/issues/ACME-12`],
      [
        "DISPATCH_URL's short <svc>.<ns> host while the dashboard is elsewhere",
        "See http://dispatch.example-ns:8766/issues/ACME-12",
        {
          DISPATCH_URL: "http://dispatch.example-ns:8766",
          DISPATCH_PUBLIC_URL: "https://dispatch.example.org",
        },
      ],
      ["an IPv4-mapped ClusterIP", "See http://[::ffff:10.96.12.34]:8766/issues/ACME-12"],
      ["an IPv4-mapped loopback address", "See http://[::ffff:127.0.0.1]:8766/issues/ACME-12"],
      ["a two-label Service host with no scheme", "See dispatch.svc:8766/issues/ACME-12"],
      ["a parenthesized .svc link before a full stop", "See (http://dispatch.example-ns.svc)."],
      [
        "DISPATCH_URL's two-label host with no scheme while the dashboard is elsewhere",
        "See dispatch.example-ns:8766/issues/ACME-12",
        {
          DISPATCH_URL: "http://dispatch.example-ns:8766",
          DISPATCH_PUBLIC_URL: "https://dispatch.example.org",
        },
      ],
      [
        "DISPATCH_URL's host in parentheses before a full stop while the dashboard is elsewhere",
        "See (http://dispatch.example-ns).",
        {
          DISPATCH_URL: "http://dispatch.example-ns:8766",
          DISPATCH_PUBLIC_URL: "https://dispatch.example.org",
        },
      ],
      [
        "DISPATCH_URL's single-label host with no scheme while the dashboard is elsewhere",
        "See dispatch:8766/issues/ACME-12",
        {
          DISPATCH_URL: "http://dispatch:8766",
          DISPATCH_PUBLIC_URL: "https://dispatch.example.org",
        },
      ],
      ["a ClusterIP with no scheme", "See 10.96.12.34:8766/issues/ACME-12"],
      ["a bracketed IPv6 literal with no scheme", "See [fd00:10:96::1234]:8766/issues/ACME-12"],
      ["a mapped IPv6 literal with no scheme", "See [::ffff:10.96.12.34]:8766/issues/ACME-12"],
      ["loopback in IPv4 shorthand", "See http://127.1:8766/issues/ACME-12"],
      ["loopback as one hex number", "See http://0x7f000001:8766/issues/ACME-12"],
      ["the unspecified IPv6 address", "See http://[::]:8766/issues/ACME-12"],
    ];
    for (const [name, text, extra] of rows) {
      test(name, async () => {
        const slack = fakeSlack({ ok: true, ts: "1.2" });
        const { env, args } = brokerEnvironment("granted", slack.url);
        await expect(
          postSlackReply({ ...reply, text }, { env: { ...env, ...extra } })
        ).rejects.toThrow(
          "nobody in Slack can open; link Dispatch's dashboard instead (dispatch prints it when DISPATCH_PUBLIC_URL is set); nothing was posted"
        );
        expect(slack.calls).toEqual([]);
        expect(() => readFileSync(args)).toThrow();
      });
    }

    const allowed: [string, string, Record<string, string>?][] = [
      ["the public dashboard", "Filed as ACME-12: https://dispatch.example.org/issues/ACME-12"],
      ["a path that merely ends in .svc", "See http://example.org/docs.svc"],
      ["a dotted word in prose", "Fixed in README.md, e.g. the setup section."],
      [
        "DISPATCH_URL's host when it is the dashboard too",
        "See https://dispatch.example.org/issues/ACME-12",
        { DISPATCH_URL: "https://dispatch.example.org" },
      ],
      ["a fraction of a CPU", "Each pod asks for 0.5 CPU."],
      ["a duration in minutes", "CI ran for 10.5 minutes on ACME-12."],
      ["a latency", "Median wait was 127.3 ms."],
      ["a price", "It costs $0.42 a run."],
      ["a p-value", "The difference holds, p < 0.05."],
      ["a package version", "pi-envoy 0.31.0 is installed."],
      ["Legion's own version", "This deployment runs Legion 10.4.0."],
      ["a tagged version", "Released as v10.4.1."],
      ["two dotted numbers", "The prefix 192.168 is private."],
      ["a dispatch:// reference", "Tracked in dispatch://ACME-12."],
      [
        "the word Dispatch before a colon while DISPATCH_URL is one label",
        "Dispatch: filed ACME-12, https://dispatch.example.org/issues/ACME-12",
        {
          DISPATCH_URL: "http://dispatch:8766",
          DISPATCH_PUBLIC_URL: "https://dispatch.example.org",
        },
      ],
      [
        "the word Dispatch before a slash while DISPATCH_URL is one label",
        "Dispatch/Legion tracks it as ACME-12.",
        {
          DISPATCH_URL: "http://dispatch:8766",
          DISPATCH_PUBLIC_URL: "https://dispatch.example.org",
        },
      ],
      ["a public IPv4-mapped address", "See http://[::ffff:8.8.8.8]/"],
      ["a public IPv6 address", "See http://[2001:db8::1]/"],
    ];
    for (const [name, text, extra] of allowed) {
      test(`posts ${name}`, async () => {
        const slack = fakeSlack({ ok: true, channel: "C00000000", ts: "1700000000.000200" });
        const { env } = brokerEnvironment("granted", slack.url);
        await expect(
          postSlackReply({ ...reply, text }, { env: { ...env, ...extra } })
        ).resolves.toMatchObject({
          ts: "1700000000.000200",
        });
        expect(slack.calls).toHaveLength(1);
      });
    }
  });

  describe("posts only in a channel, refusing a direct message, a person or a G id before the broker is asked", () => {
    const person = "is a person, and Slack delivers a post to a person as a direct message";
    for (const [channel, what] of [
      ["D0123ABCD", "is a direct message conversation"],
      ["U0123ABCD", person],
      ["W0123ABCD", person],
      ["G0123ABCD", "starts with G, which Slack gives a group direct message"],
      ["#general", "is not a Slack channel id"],
      ["@someone", "is not a Slack channel id"],
      ["c0123abcd", "is not a Slack channel id"],
      ["C0123ABCD,U0123ABCD", "is not a Slack channel id"],
    ] as const) {
      test(channel, async () => {
        const slack = fakeSlack({ ok: true, channel: "C00000000", ts: "1700000000.000200" });
        const { env, args } = brokerEnvironment("granted", slack.url);

        await expect(postSlackReply({ ...reply, channel }, { env })).rejects.toThrow(
          `${JSON.stringify(channel)} ${what}: Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message. Name a channel by its id, which starts with C (a mention's channel_id); nothing was posted`
        );
        expect(slack.calls).toEqual([]);
        expect(slack.reads).toEqual([]);
        expect(() => readFileSync(args)).toThrow();
      });
    }

    test("a C id is posted", async () => {
      const slack = fakeSlack({ ok: true, channel: "C0123ABCD", ts: "1700000000.000200" });
      const { env } = brokerEnvironment("granted", slack.url);

      await expect(postSlackReply({ ...reply, channel: "C0123ABCD" }, { env })).resolves.toEqual({
        channel: "C0123ABCD",
        threadTs: reply.threadTs,
        ts: "1700000000.000200",
      });
      expect(slack.reads).toEqual([{ authorization: "Bearer xoxb-granted", channel: "C0123ABCD" }]);
      expect(slack.calls).toHaveLength(1);
    });
  });

  describe("reads the conversation's type from conversations.info before it posts", () => {
    const posted = { ok: true, channel: "C00000000", ts: "1700000000.000200" };

    for (const [name, conversation, what] of [
      [
        "a group direct message with a C id",
        { id: "C00000000", is_im: false, is_mpim: true },
        "a group direct message",
      ],
      [
        "a direct message with a C id",
        { id: "C00000000", is_im: true, is_mpim: false },
        "a direct message",
      ],
    ] as const) {
      test(`${name} is refused`, async () => {
        const slack = fakeSlack(posted, () => Response.json({ ok: true, channel: conversation }));
        const { env } = brokerEnvironment("granted", slack.url);

        await expect(postSlackReply(reply, { env })).rejects.toThrow(
          `Slack says C00000000 is ${what}: Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message; nothing was posted`
        );
        expect(slack.reads).toHaveLength(1);
        expect(slack.calls).toEqual([]);
      });
    }

    test("a private project's grant, whose read the airlock refuses CHANNEL_NOT_ALLOWED, still posts", async () => {
      const slack = fakeSlack(
        posted,
        () =>
          new Response(
            "airlock: a private project's grant of this secret posts only with POST /api/chat.postMessage",
            {
              status: 403,
              headers: {
                "Cipher-Proxy-Code": "CHANNEL_NOT_ALLOWED",
                "Cipher-Proxy-Forwarded": "false",
              },
            }
          )
      );
      const { env } = brokerEnvironment("granted", slack.url);

      await expect(postSlackReply(reply, { env })).resolves.toMatchObject({
        ts: "1700000000.000200",
      });
      expect(slack.reads).toHaveLength(1);
      expect(slack.calls).toHaveLength(1);
    });

    for (const [name, info, why] of [
      [
        "Slack's refusal",
        () => Response.json({ ok: false, error: "channel_not_found" }),
        "channel_not_found",
      ],
      [
        "an error code slack_post does not pass on",
        () => Response.json({ ok: false, error: "made_up" }),
        "an error code slack_post does not pass on",
      ],
      [
        "an answer naming no type",
        () => Response.json({ ok: true, channel: { id: "C00000000" } }),
        "an answer that does not say whether the conversation is a direct message",
      ],
      [
        "another refusal of the airlock",
        () =>
          new Response("airlock: refused", {
            status: 403,
            headers: {
              "Cipher-Proxy-Code": "DIRECT_MESSAGE_REFUSED",
              "Cipher-Proxy-Forwarded": "false",
            },
          }),
        "HTTP 403 with a body that is not Slack's JSON",
      ],
      [
        "CHANNEL_NOT_ALLOWED that may have been forwarded",
        () =>
          new Response("airlock: refused", {
            status: 403,
            headers: {
              "Cipher-Proxy-Code": "CHANNEL_NOT_ALLOWED",
              "Cipher-Proxy-Forwarded": "unknown",
            },
          }),
        "HTTP 403 with a body that is not Slack's JSON",
      ],
    ] as const) {
      test(`${name} posts nothing`, async () => {
        const slack = fakeSlack(posted, info);
        const { env } = brokerEnvironment("granted", slack.url);

        await expect(postSlackReply(reply, { env })).rejects.toThrow(
          `slack_post could not read from Slack's conversations.info whether C00000000 is a channel (${why}), and posts only to a conversation it read as one; nothing was posted`
        );
        expect(slack.calls).toEqual([]);
      });
    }

    // If this test fails because it is brittle, delete it.
    test("a Slack that does not answer the read posts nothing", async () => {
      const { env } = brokerEnvironment("granted", `${refusingOrigin()}/api`);

      await expect(postSlackReply(reply, { env })).rejects.toThrow(
        "slack_post could not read from Slack's conversations.info whether C00000000 is a channel (Slack did not answer), and posts only to a conversation it read as one; nothing was posted"
      );
    });
  });

  test("the airlock's refusal of the post comes back as the airlock's, and says nothing was posted", async () => {
    const said =
      "airlock: Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message: Slack's conversations.info says the channel is a group direct message (answer a-1)";
    const slack = reflectingSlack(
      () =>
        new Response(`${said}\n`, {
          status: 403,
          headers: {
            "Cipher-Proxy-Code": "DIRECT_MESSAGE_REFUSED",
            "Cipher-Proxy-Forwarded": "false",
          },
        })
    );
    const { env } = brokerEnvironment("granted", slack.url);

    expect(await outcome(env)).toBe(
      `the secrets broker's airlock refused chat.postMessage (DIRECT_MESSAGE_REFUSED: ${said}); nothing was posted`
    );
    expect(slack.posts()).toBe(1);
  });

  test("Slack's refusal comes back verbatim", async () => {
    const slack = fakeSlack({ ok: false, error: "not_in_channel" });
    const { env } = brokerEnvironment("granted", slack.url);

    await expect(postSlackReply(reply, { env })).rejects.toThrow(
      "Slack refused chat.postMessage: not_in_channel"
    );
    expect(slack.calls).toHaveLength(1);
  });

  // If this test fails because it is brittle, delete it.
  test("a Slack that does not answer the post is a failure that says the message may have been posted", async () => {
    const { env } = brokerEnvironment("granted", cutPostSlack());

    await expect(postSlackReply(reply, { env })).rejects.toThrow(
      "Slack did not answer chat.postMessage: the message may have been posted, and posting it again may post it twice"
    );
  });

  test("a Slack API override that is not https or a loopback host is refused before the broker is asked", async () => {
    const { env, args } = brokerEnvironment("granted", "http://slack.example/api");

    await expect(postSlackReply(reply, { env })).rejects.toThrow(
      "SLACK_POST_API_URL must be an https URL, or http on a loopback host"
    );
    expect(() => readFileSync(args)).toThrow();
  });

  // If this test fails because it is brittle, delete it.
  test("a session without the broker's client says so and posts nothing", async () => {
    const env = { PATH: makeDirectory("empty"), SLACK_POST_SECRET_NAME: SECRET };

    await expect(postSlackReply(reply, { env })).rejects.toThrow(
      "agent-secrets is not on PATH: slack_post takes the bot token from the secrets broker, which this session is not enrolled with; nothing was posted"
    );
  });

  describe("never hands the session the token an answer carries back", () => {
    const cases: [string, (authorization: string) => Response, string][] = [
      [
        "in an error page",
        (authorization) =>
          new Response(`<html>bad gateway ${authorization}</html>`, { status: 502 }),
        "chat.postMessage answered HTTP 502 with a body that is not Slack's JSON: the message may have been posted, and posting it again may post it twice",
      ],
      [
        "as Slack's error code",
        (authorization) => Response.json({ ok: false, error: authorization }),
        "Slack refused chat.postMessage with an error code slack_post does not pass on",
      ],
      [
        "as the posted ts",
        (authorization) => Response.json({ ok: true, channel: "C00000000", ts: authorization }),
        "chat.postMessage answered ok with a ts or channel that is not Slack's: the message may have been posted, and posting it again may post it twice",
      ],
      [
        "as the posted channel",
        (authorization) =>
          Response.json({ ok: true, channel: authorization, ts: "1700000000.000200" }),
        "chat.postMessage answered ok with a ts or channel that is not Slack's: the message may have been posted, and posting it again may post it twice",
      ],
    ];
    for (const [name, answer, want] of cases) {
      test(name, async () => {
        const slack = reflectingSlack(answer);
        const { env } = brokerEnvironment("granted", slack.url);

        const said = await outcome(env);

        expect(slack.posts()).toBe(1);
        expect(said).not.toContain("xoxb-granted");
        expect(said).toContain(want);
      });
    }

    const reads: [string, (authorization: string) => Response, string][] = [
      [
        "in the read's error page",
        (authorization) =>
          new Response(`<html>bad gateway ${authorization}</html>`, { status: 502 }),
        "(HTTP 502 with a body that is not Slack's JSON)",
      ],
      [
        "as the read's error code",
        (authorization) => Response.json({ ok: false, error: authorization }),
        "(an error code slack_post does not pass on)",
      ],
    ];
    for (const [name, info, want] of reads) {
      test(name, async () => {
        const slack = reflectingSlack(() => Response.json({ ok: true, ts: "1.2" }), info);
        const { env } = brokerEnvironment("granted", slack.url);

        const said = await outcome(env);

        expect(slack.posts()).toBe(0);
        expect(said).not.toContain("xoxb-granted");
        expect(said).toContain(want);
        expect(said).toContain("nothing was posted");
      });
    }
  });

  test("a Slack error code it knows comes back as Slack spelled it", async () => {
    for (const code of ["channel_not_found", "is_archived", "ratelimited", "invalid_auth"]) {
      const slack = fakeSlack({ ok: false, error: code });
      const { env } = brokerEnvironment("granted", slack.url);
      expect(await outcome(env)).toBe(`Slack refused chat.postMessage: ${code}`);
    }
  });

  describe("the airlock's said field does not split a surrogate pair or leak a token fragment", () => {
    test("an airlock body with an astral character at the 600-unit boundary is clipped without splitting the pair", async () => {
      const body = `${"a".repeat(599)}${String.fromCodePoint(0x1f600)}z`;
      const slack = reflectingSlack(
        () =>
          new Response(body, {
            status: 403,
            headers: {
              "Cipher-Proxy-Code": "TEST_UNICODE",
              "Cipher-Proxy-Forwarded": "false",
            },
          })
      );
      const { env } = brokerEnvironment("granted", slack.url);

      const said = await outcome(env);
      expect(said).not.toMatch(/[\uD800-\uDFFF]/u);
      expect(said).toContain("TEST_UNICODE");
      expect(said).toContain("a".repeat(599));
      expect(said).not.toContain(String.fromCodePoint(0x1f600));
    });

    test("a token that straddles the 600-unit boundary is fully masked before clipping", async () => {
      const token = "xoxb-granted";
      const pad = "a".repeat(590);
      const body = `${pad}${token}tail`;
      const slack = reflectingSlack(
        () =>
          new Response(body, {
            status: 403,
            headers: {
              "Cipher-Proxy-Code": "TOKEN_LEAK",
              "Cipher-Proxy-Forwarded": "false",
            },
          })
      );
      const { env } = brokerEnvironment("granted", slack.url);

      const said = await outcome(env);
      expect(said).not.toContain(token);
      expect(said).not.toContain(token.slice(0, 6));
      expect(said).toContain("[redacted]");
      expect(said).toContain("TOKEN_LEAK");
    });

    test("trim and first-line selection are unchanged after token masking", async () => {
      const firstLine = "first line here";
      const body = `  ${firstLine}\nsecond line  `;
      const slack = reflectingSlack(
        () =>
          new Response(body, {
            status: 403,
            headers: {
              "Cipher-Proxy-Code": "TRIM_TEST",
              "Cipher-Proxy-Forwarded": "false",
            },
          })
      );
      const { env } = brokerEnvironment("granted", slack.url);

      const said = await outcome(env);
      expect(said).toContain(`TRIM_TEST: ${firstLine}`);
      expect(said).not.toContain("second line");
    });

    test("a trimmed token masks even when the stored value has trailing whitespace", async () => {
      const body = `prefix xoxb-granted!suffix`;
      const slack = reflectingSlack(
        () =>
          new Response(body, {
            status: 403,
            headers: { "Cipher-Proxy-Code": "TRIMMED_TOKEN", "Cipher-Proxy-Forwarded": "false" },
          })
      );
      const { env } = brokerEnvironment("trailing-space", slack.url);
      const said = await outcome(env);
      expect(said).not.toContain("xoxb-granted");
      expect(said).toContain("[redacted]");
      expect(said).toContain("TRIMMED_TOKEN");
    });

    test("a partial token fragment moved into view by masking is itself masked", async () => {
      const token = "xoxb-granted";
      const piece = token.slice(0, 8);
      const filler = "Z".repeat(9);
      const body = `${"a".repeat(580)}${token}${filler}${piece}VISIBLE`;
      const slack = reflectingSlack(
        () =>
          new Response(body, {
            status: 403,
            headers: { "Cipher-Proxy-Code": "PARTIAL_MOVED", "Cipher-Proxy-Forwarded": "false" },
          })
      );
      const { env } = brokerEnvironment("granted", slack.url);
      const said = await outcome(env);
      expect(said).not.toContain(token);
      expect(said).not.toContain(piece);
      expect(said).toContain("[redacted]");
      expect(said).toContain(filler + "[");
      expect(said).toContain("PARTIAL_MOVED");
    });

    test("a surrogate pair at a piece match boundary is extended into the masked span", async () => {
      const body = `${"xoxb-granted".slice(0, 8)}${String.fromCodePoint(0x1f600)}rest`;
      const slack = reflectingSlack(
        () =>
          new Response(body, {
            status: 403,
            headers: { "Cipher-Proxy-Code": "PAIR_AT_EDGE", "Cipher-Proxy-Forwarded": "false" },
          })
      );
      const { env } = brokerEnvironment("granted", slack.url);
      const said = await outcome(env);
      expect(said).not.toMatch(/[\uD800-\uDFFF]/u);
      expect(said).toContain("[redacted]");
      expect(said).toContain("rest");
      expect(said).toContain("PAIR_AT_EDGE");
    });
  });
});

describe("the trailing punctuation a reply's URL is read without", () => {
  async function readsFor(text: string): Promise<number> {
    const before = trailingPunctuationReads();
    await expect(
      postSlackReply({ ...reply, text }, { env: { PATH: "", SLACK_POST_SECRET_NAME: SECRET } })
    ).rejects.toThrow("agent-secrets is not on PATH");
    return trailingPunctuationReads() - before;
  }

  const n = 20_000;

  test("a URL that ends in a run of marks costs the run once", async () => {
    const short = await readsFor(`see https://example.com${".".repeat(n)}`);
    const long = await readsFor(`see https://example.com${".".repeat(2 * n)}`);
    expect(short).toBe(n + 1);
    expect(long).toBe(2 * n + 1);
  });

  test("a run of marks followed by a letter costs one read", async () => {
    expect(await readsFor(`see https://example.com${".".repeat(n)}b`)).toBe(1);
    expect(await readsFor(`see https://example.com${".".repeat(2 * n)}b`)).toBe(1);
  });
});
