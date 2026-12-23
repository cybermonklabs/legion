import { describe, expect, test } from "bun:test";
import dedupeKeys from "../fixtures/dedupe-keys.json";
import sessionNotices from "../fixtures/role-notices/session.json";
import { dedupeKeyNamesItsEvent, EnvelopeSchema } from "./envelope";
import {
  dispatchDocumentSubject,
  GHOSTWISPR_TOPIC_PREFIX,
  ghostWisprSubject,
  githubDefaultBranchWorkflowAction,
  githubDefaultBranchWorkflowSubject,
  githubJobSubject,
  githubPushSubject,
  githubResourceSubject,
  githubSubject,
  githubWorkflowSubject,
  isGithubDefaultBranchWorkflowSubject,
  legacyAgentSubject,
  SUBJECT_MAX_BYTES,
  sanitizeSubjectSegment,
  slackSubject,
  slackThreadSubject,
  whatsappSubject,
} from "./subject";

const buildEnvelope = (overrides: Record<string, unknown> = {}) => ({
  event_id: "evt-1",
  source: "agent",
  source_event_id: "src-1",
  topic: legacyAgentSubject("ses_123"),
  dedupe_key: "agent.ses_123.src-1",
  issued_at: Date.now(),
  payload_summary: "hello",
  trace_id: "trace-1",
  ...overrides,
});

const expectInvalidFields = (overrides: Record<string, unknown>, expectedFields: string[]) => {
  const result = EnvelopeSchema.safeParse(buildEnvelope(overrides));

  expect(result.success).toBe(false);
  if (result.success) {
    throw new Error("expected parse to fail");
  }

  expect(result.error.issues.map((issue) => issue.path.join("."))).toEqual(
    expect.arrayContaining(expectedFields)
  );
};

describe("EnvelopeSchema", () => {
  test("refuses a format below one", () => {
    expectInvalidFields({ format: 0 }, ["format"]);
  });

  // A higher format names the reader its body waits for, as decodeEnvelope and Go's EnvelopeFormat
  // read it, so a whole format past Number.MAX_SAFE_INTEGER is one too; other integers stay safe.
  test("takes a whole format past the safe integers, where issued_at stays a safe integer", () => {
    for (const format of [2 ** 53, 1e30]) {
      expect(EnvelopeSchema.safeParse(buildEnvelope({ format })).success).toBe(true);
    }
    expectInvalidFields({ issued_at: 2 ** 53 }, ["issued_at"]);
  });

  test("accepts the envoy envelope shape", () => {
    const item = EnvelopeSchema.parse(buildEnvelope());

    expect(item).toMatchObject({
      source: "agent",
      topic: legacyAgentSubject("ses_123"),
      dedupe_key: "agent.ses_123.src-1",
    });
  });

  test("keeps GitHub's event and body, or the marker that stands for a body too large", () => {
    const github = {
      source: "github",
      topic: githubSubject("acme", "widgets", "pr.7"),
      dedupe_key: "github.d-7",
      payload: '{"kind":"pr"}',
      github_event: "pull_request",
    };
    const whole = EnvelopeSchema.parse(buildEnvelope({ ...github, github_body: '{"number":7}' }));
    expect(whole).toMatchObject({ github_event: "pull_request", github_body: '{"number":7}' });
    const omitted = {
      body_omitted: "past max_payload less the headroom",
      body_bytes: 2_000_000,
      event: "pull_request",
      action: "opened",
      delivery: "d-7",
      repository: "acme/widgets",
      object_id: "1000001",
      number: "7",
      head_sha: "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
    };
    const marker = EnvelopeSchema.parse(buildEnvelope({ ...github, github_body_omitted: omitted }));
    expect(marker.github_body_omitted).toEqual(omitted);
    expectInvalidFields({ ...github, github_body: "" }, ["github_body"]);
    expectInvalidFields({ ...github, github_body_omitted: { ...omitted, repository: "" } }, [
      "github_body_omitted.repository",
    ]);
  });

  test("accepts optional envelope fields", () => {
    const item = EnvelopeSchema.parse(
      buildEnvelope({
        source_session: "ses_456",
        expires_at: Date.now() + 60_000,
        payload_ref: "nats://payloads/evt-1",
      })
    );

    expect(item).toMatchObject({
      source_session: "ses_456",
      payload_ref: "nats://payloads/evt-1",
    });
    expect(typeof item.expires_at).toBe("number");
  });

  test("reads a role frame's holder epoch as a positive whole number, and an envelope without one as before", () => {
    const epoch = 1794992400000000;
    expect(EnvelopeSchema.parse(buildEnvelope({ holder_epoch: epoch })).holder_epoch).toBe(epoch);
    expect("holder_epoch" in EnvelopeSchema.parse(buildEnvelope({}))).toBe(false);
    for (const bad of [0, -1, 1.5]) {
      expect(EnvelopeSchema.safeParse(buildEnvelope({ holder_epoch: bad })).success).toBe(false);
    }
  });

  // The epoch is the pair (holder_generation, holder_epoch). A carrier keeps both fields as they
  // came: the pair, the count alone that a claim before leases carries, and neither.
  describe("holder generation", () => {
    const epoch = 1794992400000000;
    const forms: [string, Record<string, unknown>, Record<string, number>][] = [
      [
        "the pair",
        { holder_epoch: epoch, holder_generation: 3 },
        { holder_epoch: epoch, holder_generation: 3 },
      ],
      [
        "the pair at generation 0",
        { holder_epoch: epoch, holder_generation: 0 },
        { holder_epoch: epoch, holder_generation: 0 },
      ],
      ["the count alone", { holder_epoch: epoch }, { holder_epoch: epoch }],
      ["neither", {}, {}],
    ];
    for (const [name, fields, kept] of forms) {
      test(`keeps ${name} as it came`, () => {
        const item = EnvelopeSchema.parse(buildEnvelope(fields));
        const carried = JSON.parse(JSON.stringify(item)) as Record<string, unknown>;
        expect({
          holder_epoch: carried.holder_epoch,
          holder_generation: carried.holder_generation,
        }).toEqual({ holder_epoch: undefined, holder_generation: undefined, ...kept });
        expect("holder_generation" in carried).toBe("holder_generation" in kept);
      });
    }
    test("refuses a generation that is no whole number at or above 0", () => {
      for (const bad of [-1, 1.5, "3"]) {
        expect(
          EnvelopeSchema.safeParse(buildEnvelope({ holder_epoch: epoch, holder_generation: bad }))
            .success
        ).toBe(false);
      }
    });
  });

  // read_state is an open string: absent is the native path, and every present value, the empty
  // string and one no reader knows yet included, is kept verbatim apart from absence.
  describe("read_state", () => {
    test("keeps an absent read_state absent", () => {
      const carried = JSON.parse(JSON.stringify(EnvelopeSchema.parse(buildEnvelope({}))));
      expect("read_state" in carried).toBe(false);
    });
    for (const [name, value] of [
      ["unknown", "unknown"],
      ["an unfamiliar value", "some-future-state"],
      ["the empty string", ""],
    ] as const) {
      test(`keeps ${name} present and verbatim`, () => {
        const carried = JSON.parse(
          JSON.stringify(EnvelopeSchema.parse(buildEnvelope({ read_state: value })))
        );
        expect("read_state" in carried).toBe(true);
        expect(carried.read_state).toBe(value);
      });
    }
    test("refuses a read_state that is no string", () => {
      expect(EnvelopeSchema.safeParse(buildEnvelope({ read_state: 1 })).success).toBe(false);
    });
  });

  test("accepts signal-quality envelope fields", () => {
    const item = EnvelopeSchema.parse(
      buildEnvelope({
        sender: {
          session_id: "session-1",
          machine: "example-host",
          cwd: "/workspace",
          title: "Controller",
          roles: ["legion-controller"],
        },
        in_reply_to: "evt-0",
        supersedes: "evt-old",
        urgency: "blocking",
        expects_reply: "required",
        expires_at: 1_725_686_400_000,
      })
    );

    expect(item.sender).toEqual({
      session_id: "session-1",
      machine: "example-host",
      cwd: "/workspace",
      title: "Controller",
      roles: ["legion-controller"],
    });
    expect(item).toMatchObject({
      in_reply_to: "evt-0",
      supersedes: "evt-old",
      urgency: "blocking",
      expects_reply: "required",
      expires_at: 1_725_686_400_000,
    });
  });
  test("rejects malformed signal-quality envelope fields", () => {
    expectInvalidFields(
      {
        expects_reply: "soon",
        sender: { session_id: "" },
        in_reply_to: "",
        supersedes: "",
      },
      ["expects_reply", "sender.session_id", "in_reply_to", "supersedes"]
    );
  });

  test("reads no reply as the literal false and no longer as the word none", () => {
    const item = EnvelopeSchema.parse(buildEnvelope({ expects_reply: false }));

    expect(item.expects_reply).toBe(false);
    expectInvalidFields({ expects_reply: "none" }, ["expects_reply"]);
  });

  test("rejects unrecognized urgency", () => {
    expectInvalidFields({ urgency: "urgent" }, ["urgency"]);
  });

  test("accepts ghostwispr source", () => {
    const item = EnvelopeSchema.parse(
      buildEnvelope({
        event_id: "evt-2",
        source: "ghostwispr",
        source_event_id: "gw-delivery-1",
        topic: ghostWisprSubject("20260326041405", "session.ended"),
        dedupe_key: "ghostwispr.gw-delivery-1",
        payload_summary: "ghostwispr session_ended for session 20260326041405",
        trace_id: "trace-2",
      })
    );

    expect(item).toMatchObject({
      source: "ghostwispr",
      topic: ghostWisprSubject("20260326041405", "session.ended"),
    });
  });

  test("accepts legion-daemon source, a Legion daemon's github_rate message", () => {
    const id =
      "github-rate.legion-daemon.box-lnx-7.box-lnx-7/4242.1797642123456000000.app.5341305.1";
    const item = EnvelopeSchema.parse(
      buildEnvelope({
        source: "legion-daemon",
        source_event_id: id,
        topic: "notifications.envoy.github_rate._app.5341305",
        dedupe_key: id,
      })
    );

    expect(item).toMatchObject({ source: "legion-daemon", dedupe_key: id });
  });

  test("accepts human source", () => {
    const item = EnvelopeSchema.parse(buildEnvelope({ source: "human" }));

    expect(item.source).toBe("human");
  });

  test("accepts dispatch source", () => {
    const item = EnvelopeSchema.parse(buildEnvelope({ source: "dispatch" }));

    expect(item.source).toBe("dispatch");
  });

  test("accepts dispatch-repair source", () => {
    const item = EnvelopeSchema.parse(buildEnvelope({ source: "dispatch-repair" }));

    expect(item.source).toBe("dispatch-repair");
  });

  test("accepts envoy source for delivery exceptions", () => {
    const item = EnvelopeSchema.parse(
      buildEnvelope({
        source: "envoy",
        source_event_id: "evt-original",
        topic: "notifications.envoy.exceptions.notifications.role.legion-controller",
        dedupe_key: "envoy.exception.evt-1",
      })
    );

    expect(item.source).toBe("envoy");
  });

  describe("role notice corpus", () => {
    const notice = (name: string) => {
      const found = sessionNotices.cases.find((row) => row.name === name);
      if (found === undefined) throw new Error(`session.json holds no notice named ${name}`);
      return found;
    };

    test.each(
      sessionNotices.cases
        .filter(({ nats_msg_id }) => nats_msg_id.startsWith("role-expired:"))
        .map((row) => [row.name, row] as const)
    )("round-trips the complete notice id for %s", (_name, row) => {
      const written = JSON.parse(row.body);
      const decoded = EnvelopeSchema.parse(written);
      const carried = EnvelopeSchema.parse(JSON.parse(JSON.stringify(decoded)));

      for (const envelope of [decoded, carried]) {
        expect(envelope.event_id).toBe(row.nats_msg_id);
        expect(envelope.dedupe_key).toBe(row.nats_msg_id);
        expect(envelope.source).toBe("envoy");
        expect(envelope.topic).toBe(row.subject);
        expect(dedupeKeyNamesItsEvent(envelope)).toBe(false);
      }
      expect(carried).toEqual(written);
    });

    test.each([
      ["expired-redelivered", true],
      ["expired-another-nonce", false],
    ] as const)("%s retains whether this is the same notice", (name, sameNotice) => {
      const first = EnvelopeSchema.parse(JSON.parse(notice("expired").body));
      const other = EnvelopeSchema.parse(JSON.parse(notice(name).body));

      expect(other.source_event_id).toBe(first.source_event_id);
      expect(other.payload).toBe(first.payload);
      expect(other.event_id === first.event_id).toBe(sameNotice);
      expect(other.dedupe_key === first.dedupe_key).toBe(sameNotice);
    });

    test("round-trips the listener's legacy dead-letter identity without a service nonce", () => {
      const row = notice("listener-dead-letter");
      const written = JSON.parse(row.body);
      const decoded = EnvelopeSchema.parse(written);
      const carried = EnvelopeSchema.parse(JSON.parse(JSON.stringify(decoded)));

      expect(carried.event_id.startsWith("role-expired:")).toBe(false);
      expect(carried.dedupe_key).toBe(row.nats_msg_id);
      expect(carried.source).toBe("envoy");
      expect(dedupeKeyNamesItsEvent(carried)).toBe(false);
      expect(carried).toEqual(written);
    });
  });

  test("rejects unknown source with a source validation issue", () => {
    expectInvalidFields({ source: "unknown" }, ["source"]);
  });

  test("rejects empty required string fields", () => {
    expectInvalidFields({ topic: "" }, ["topic"]);
  });

  test("rejects non-integer timestamps", () => {
    expectInvalidFields({ issued_at: 1.5, expires_at: 2.5 }, ["issued_at", "expires_at"]);
  });
});

test("builds a project document Dispatch subject", () => {
  expect(dispatchDocumentSubject("CORE", "runbook-md", ">")).toBe(
    "notifications.dispatch.document.CORE.runbook-md.>"
  );
});

describe("githubResourceSubject", () => {
  test("returns base resource subject for PR", () => {
    expect(githubResourceSubject("acme", "widgets", "pr", 42)).toBe(
      "notifications.github.acme.widgets.pr.42"
    );
  });

  test("returns base resource subject for issue", () => {
    expect(githubResourceSubject("sjawhar", "legion", "issue", 185)).toBe(
      "notifications.github.sjawhar.legion.issue.185"
    );
  });

  test("accepts string resource number", () => {
    expect(githubResourceSubject("acme", "widgets", "pr", "99")).toBe(
      "notifications.github.acme.widgets.pr.99"
    );
  });

  test("is consistent with githubSubject prefix", () => {
    const resource = githubResourceSubject("acme", "widgets", "pr", 7);
    const repoLevel = githubSubject("acme", "widgets", "pr");
    expect(resource.startsWith(`${repoLevel}.`)).toBe(true);
  });
});

// A GitHub repository's name may hold a dot, and a NATS subject splits on dots, so every GitHub
// subject writes the owner and the name each as one segment, a dot as `_` (sanitizeSubjectSegment):
// `sjawhar/.github` is otherwise an empty token no stream stores, and `acme/a.b` lands inside
// `acme/a`'s `notifications.github.acme.a.>`. A name without a dot is written as it is.
test("GitHub subjects write a dotted owner or name as one segment", () => {
  expect(githubSubject("sjawhar", ".github", "mention")).toBe(
    "notifications.github.sjawhar._github.mention"
  );
  expect(githubResourceSubject("acme", "a.b", "pr", 7)).toBe("notifications.github.acme.a_b.pr.7");
  expect(githubPushSubject("my-org", "a_b.c", "branch", "legion/X-1")).toBe(
    "notifications.github.my-org.a_b_c.push.branch.legion/X-1"
  );
  expect(githubWorkflowSubject("acme", "site.io", "ci.yml", "completed")).toBe(
    "notifications.github.acme.site_io.workflow.ci_yml.completed"
  );
  expect(githubJobSubject("acme", "site.io", 500, "completed")).toBe(
    "notifications.github.acme.site_io.job.500.completed"
  );
  expect(githubSubject("acme", "widgets", "pr.7.checks")).toBe(
    "notifications.github.acme.widgets.pr.7.checks"
  );
});

describe("ghostWisprSubject", () => {
  test("returns session.ended topic", () => {
    expect(ghostWisprSubject("20260326041405", "session.ended")).toBe(
      "notifications.ghostwispr.20260326041405.session.ended"
    );
  });

  test("returns summary.ready topic", () => {
    expect(ghostWisprSubject("20260326041629", "summary.ready")).toBe(
      "notifications.ghostwispr.20260326041629.summary.ready"
    );
  });

  test("returns session.started topic", () => {
    expect(ghostWisprSubject("20260326041405", "session.started")).toBe(
      "notifications.ghostwispr.20260326041405.session.started"
    );
  });

  test("starts with GHOSTWISPR_TOPIC_PREFIX", () => {
    const topic = ghostWisprSubject("20260326041405", "session.ended");
    expect(topic.startsWith(GHOSTWISPR_TOPIC_PREFIX)).toBe(true);
  });
});

describe("whatsappSubject", () => {
  test("returns message topic", () => {
    expect(whatsappSubject("15551234567", "5551234567@s.whatsapp.net", "message")).toBe(
      "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message"
    );
  });

  test("returns different kind", () => {
    expect(whatsappSubject("15551234567", "5551234567@s.whatsapp.net", "status")).toBe(
      "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.status"
    );
  });

  test("accepts whatsapp source in envelope", () => {
    const item = EnvelopeSchema.parse(
      buildEnvelope({
        event_id: "evt-wa",
        source: "whatsapp",
        source_event_id: "whatsapp://messages/15551234567/5551234567@s.whatsapp.net",
        topic: whatsappSubject("15551234567", "5551234567@s.whatsapp.net", "message"),
        dedupe_key: "whatsapp.15551234567.5551234567@s.whatsapp.net.1712345678000",
        payload_summary: "WhatsApp message in chat 5551234567@s.whatsapp.net",
        trace_id: "trace-wa",
      })
    );

    expect(item.source).toBe("whatsapp");
  });
});

describe("sanitizeSubjectSegment", () => {
  test("replaces dots with underscores", () => {
    expect(sanitizeSubjectSegment("ci.yml")).toBe("ci_yml");
    expect(sanitizeSubjectSegment("v1.0.0")).toBe("v1_0_0");
  });

  test("leaves dotless values unchanged", () => {
    expect(sanitizeSubjectSegment("main")).toBe("main");
    expect(sanitizeSubjectSegment("")).toBe("");
  });

  test("preserves slashes", () => {
    expect(sanitizeSubjectSegment("feat/foo")).toBe("feat/foo");
  });

  test("replaces whitespace and wildcards, which a published subject may not hold", () => {
    expect(sanitizeSubjectSegment("my ci.yml")).toBe("my_ci_yml");
    expect(sanitizeSubjectSegment("a\tb\rc\nd")).toBe("a_b_c_d");
    expect(sanitizeSubjectSegment("feat/*>")).toBe("feat/__");
  });
});

describe("slackThreadSubject", () => {
  test("normalizes thread_ts dot to underscore", () => {
    expect(slackThreadSubject("T123", "C456", "1234567890.123456", "message")).toBe(
      "notifications.slack.T123.C456.thread.1234567890_123456.message"
    );
  });

  test("returns mention kind for app_mention threads", () => {
    expect(slackThreadSubject("T123", "C456", "1234567890.123456", "mention")).toBe(
      "notifications.slack.T123.C456.thread.1234567890_123456.mention"
    );
  });

  test("is consistent with slackSubject prefix", () => {
    const thread = slackThreadSubject("T123", "C456", "1234567890.123456", "message");
    const channel = slackSubject("T123", "C456", "thread");
    expect(thread.startsWith(`${channel}.`)).toBe(true);
  });
});

describe("githubPushSubject", () => {
  test("types a 600-character literal ref as its own subject", () => {
    // The segment's type recurses once per character, which the compiler bounds unless the
    // recursion is in tail position; a long literal must still type, and as the sanitized segment.
    const subject: "notifications.github.acme.widgets.push.branch.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb_c_deeeeee" =
      githubPushSubject(
        "acme",
        "widgets",
        "branch",
        "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.c.deeeeee"
      );
    expect(subject).toBe(
      "notifications.github.acme.widgets.push.branch.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb_c_deeeeee"
    );
  });

  test("returns branch push subject", () => {
    expect(githubPushSubject("acme", "widgets", "branch", "main")).toBe(
      "notifications.github.acme.widgets.push.branch.main"
    );
  });

  test("returns tag push subject and sanitizes dots", () => {
    expect(githubPushSubject("acme", "widgets", "tag", "v1.0.0")).toBe(
      "notifications.github.acme.widgets.push.tag.v1_0_0"
    );
  });

  test("sanitizes dots in branch names", () => {
    expect(githubPushSubject("sjawhar", "legion", "branch", "release.v2")).toBe(
      "notifications.github.sjawhar.legion.push.branch.release_v2"
    );
  });

  test("preserves slashes in branch names", () => {
    expect(githubPushSubject("acme", "widgets", "branch", "feat/foo")).toBe(
      "notifications.github.acme.widgets.push.branch.feat/foo"
    );
  });

  test("is consistent with githubSubject prefix", () => {
    const push = githubPushSubject("acme", "widgets", "branch", "main");
    const repoLevel = githubSubject("acme", "widgets", "push");
    expect(push.startsWith(`${repoLevel}.`)).toBe(true);
  });

  // Git bounds no ref's length, and the bus refuses a subject past SUBJECT_MAX_BYTES. The expected
  // subjects are the ones the Go side's GithubPushSubject builds
  // (packages/envoy/internal/contracts/push_subject_test.go).
  describe("a ref past the subject bound", () => {
    const prefix = "notifications.github.acme.widgets.push.branch.";
    const room = SUBJECT_MAX_BYTES - prefix.length;
    const bytes = (subject: string) => new TextEncoder().encode(subject).length;

    test("names a ref whole in a subject of exactly the bound", () => {
      const ref = "a".repeat(room);
      expect(githubPushSubject("acme", "widgets", "branch", ref)).toBe(`${prefix}${ref}`);
    });

    test("cuts a ref one byte over to fit, ending in ~ and its digest", () => {
      const subject = githubPushSubject("acme", "widgets", "branch", "a".repeat(room + 1));
      expect(subject.startsWith(`${prefix}${"a".repeat(room - 17)}~`)).toBe(true);
      expect(bytes(subject)).toBe(SUBJECT_MAX_BYTES);
    });

    // The subject's type names the uncut ref, so these read it as a string.
    test("gives two 5,000-byte refs sharing the kept text two subjects", () => {
      const kept = `${prefix}${"a".repeat(room - 17)}`;
      expect<string>(githubPushSubject("acme", "widgets", "branch", "a".repeat(5000))).toBe(
        `${kept}~c526c6222044dab5`
      );
      expect<string>(githubPushSubject("acme", "widgets", "branch", `${"a".repeat(4999)}b`)).toBe(
        `${kept}~dedc26db66630d52`
      );
    });

    test("digests the ref, not its sanitized segment", () => {
      expect(githubPushSubject("acme", "widgets", "branch", "a.".repeat(2500))).not.toBe(
        githubPushSubject("acme", "widgets", "branch", "a_".repeat(2500))
      );
    });

    test("keeps whole 4-byte runes under the longest owner and repository", () => {
      const owner = "o".repeat(39);
      const repo = "r".repeat(100);
      const runePrefix = `notifications.github.${owner}.${repo}.push.tag.`;
      const subject = githubPushSubject(owner, repo, "tag", "𝔸".repeat(1250));
      const runes = Math.floor((SUBJECT_MAX_BYTES - runePrefix.length - 17) / 4);
      expect(subject.startsWith(`${runePrefix}${"𝔸".repeat(runes)}~`)).toBe(true);
      expect(bytes(subject)).toBeLessThanOrEqual(SUBJECT_MAX_BYTES);
      expect(bytes(subject)).toBeGreaterThan(SUBJECT_MAX_BYTES - 4);
    });
  });
});

describe("githubWorkflowSubject", () => {
  test("returns in_progress workflow subject and sanitizes filename dots", () => {
    expect(githubWorkflowSubject("acme", "widgets", "ci.yml", "in_progress")).toBe(
      "notifications.github.acme.widgets.workflow.ci_yml.in_progress"
    );
  });

  test("returns completed workflow subject for .yaml extension", () => {
    expect(githubWorkflowSubject("acme", "widgets", "release-prod.yaml", "completed")).toBe(
      "notifications.github.acme.widgets.workflow.release-prod_yaml.completed"
    );
  });

  test("returns requested workflow subject", () => {
    expect(githubWorkflowSubject("sjawhar", "legion", "ci.yml", "requested")).toBe(
      "notifications.github.sjawhar.legion.workflow.ci_yml.requested"
    );
  });

  test("is consistent with githubSubject prefix", () => {
    const workflow = githubWorkflowSubject("acme", "widgets", "ci.yml", "completed");
    const repoLevel = githubSubject("acme", "widgets", "workflow");
    expect(workflow.startsWith(`${repoLevel}.`)).toBe(true);
  });
});

// A run of a workflow on its repository's default branch, of the repository's own head, is also
// published under a subject that names its trigger event. Each segment is one, sanitized as the
// workflow subject's file is; the Go side's GithubDefaultBranchWorkflowSubject builds the same
// subject from the dotted row below (TestGithubSubjectsWriteADottedOwnerOrNameAsOneSegment in
// packages/envoy/internal/contracts).
describe("githubDefaultBranchWorkflowSubject", () => {
  test("names the run's file, action and event after default_branch.workflow", () => {
    // The type names the subject too, so a caller that builds one holds its literal.
    const subject: "notifications.github.acme.widgets.default_branch.workflow.nightly_yaml.completed.schedule" =
      githubDefaultBranchWorkflowSubject(
        "acme",
        "widgets",
        "nightly.yaml",
        "completed",
        "schedule"
      );
    expect(subject).toBe(
      "notifications.github.acme.widgets.default_branch.workflow.nightly_yaml.completed.schedule"
    );
  });

  test("writes a dotted owner, repository and file each as one segment", () => {
    expect(
      githubDefaultBranchWorkflowSubject(
        "acme.co",
        "site.io",
        "ci.yml",
        "completed",
        "workflow_dispatch"
      )
    ).toBe(
      "notifications.github.acme_co.site_io.default_branch.workflow.ci_yml.completed.workflow_dispatch"
    );
  });

  test("writes whitespace and wildcards in a file or an event as _", () => {
    expect(
      githubDefaultBranchWorkflowSubject("acme", "widgets", "my ci*.yml", "completed", "a>b")
    ).toBe("notifications.github.acme.widgets.default_branch.workflow.my_ci__yml.completed.a_b");
  });

  test("is consistent with githubSubject prefix", () => {
    const copy = githubDefaultBranchWorkflowSubject(
      "acme",
      "widgets",
      "ci.yml",
      "completed",
      "push"
    );
    expect(copy.startsWith(`${githubSubject("acme", "widgets", "default_branch")}.workflow.`)).toBe(
      true
    );
  });

  test("isGithubDefaultBranchWorkflowSubject holds for what it builds and for nothing else", () => {
    expect(
      isGithubDefaultBranchWorkflowSubject(
        githubDefaultBranchWorkflowSubject("acme.co", "site.io", "ci.yml", "completed", "schedule")
      )
    ).toBe(true);
    for (const subject of [
      "",
      githubWorkflowSubject("acme", "widgets", "ci.yml", "completed"),
      githubJobSubject("acme", "widgets", 500, "completed"),
      githubSubject("acme", "widgets", "default_branch"),
      "notifications.github.acme.widgets.default_branch.workflow.ci_yml.completed",
      "notifications.github.acme.widgets.default_branch.workflow.ci_yml.completed.schedule.extra",
      "notifications.github.acme.widgets.default_branch.workflow.ci_yml.completed.",
      "notifications.github.acme..default_branch.workflow.ci_yml.completed.schedule",
      "notifications.github.acme.widgets.default_branch.push.ci_yml.completed.schedule",
      "notifications.slack.acme.widgets.default_branch.workflow.ci_yml.completed.schedule",
      "notifications.slack.T0.C0.mention",
      "events.github.acme.widgets.default_branch.workflow.ci_yml.completed.schedule",
      "notifications.github.acme.widgets.branch.workflow.ci_yml.completed.schedule",
    ]) {
      expect([subject, isGithubDefaultBranchWorkflowSubject(subject)]).toEqual([subject, false]);
      expect([subject, githubDefaultBranchWorkflowAction(subject)]).toEqual([subject, undefined]);
    }
  });

  test("githubDefaultBranchWorkflowAction reads known and unknown nonempty actions", () => {
    for (const action of ["requested", "in_progress", "completed"] as const) {
      const subject = githubDefaultBranchWorkflowSubject(
        "acme",
        "widgets",
        "nightly.yaml",
        action,
        "schedule"
      );
      expect(githubDefaultBranchWorkflowAction(subject)).toBe(action);
      expect(isGithubDefaultBranchWorkflowSubject(subject)).toBe(true);
    }
    expect(
      githubDefaultBranchWorkflowAction(
        githubDefaultBranchWorkflowSubject("acme.co", "site.io", "ci.yml", "completed", "push")
      )
    ).toBe("completed");

    const subject =
      "notifications.github.acme.widgets.default_branch.workflow.nightly_yaml.unknown_future_action.schedule";
    expect(githubDefaultBranchWorkflowAction(subject)).toBe("unknown_future_action");
    expect(isGithubDefaultBranchWorkflowSubject(subject)).toBe(true);
  });

  test("githubDefaultBranchWorkflowAction rejects every empty token like the subject guard", () => {
    const tokens = githubDefaultBranchWorkflowSubject(
      "acme",
      "widgets",
      "nightly.yaml",
      "completed",
      "schedule"
    ).split(".");
    for (let index = 0; index < tokens.length; index++) {
      const invalidTokens = [...tokens];
      invalidTokens[index] = "";
      const subject = invalidTokens.join(".");
      expect([subject, githubDefaultBranchWorkflowAction(subject)]).toEqual([subject, undefined]);
      expect([subject, isGithubDefaultBranchWorkflowSubject(subject)]).toEqual([subject, false]);
    }
  });
});

describe("githubJobSubject", () => {
  test("names the run whose Actions job finished", () => {
    expect(githubJobSubject("acme", "widgets", 500, "completed")).toBe(
      "notifications.github.acme.widgets.job.500.completed"
    );
    expect(githubJobSubject("sjawhar", "legion", "38230245571", "completed")).toBe(
      "notifications.github.sjawhar.legion.job.38230245571.completed"
    );
  });

  test("is consistent with githubSubject prefix", () => {
    const job = githubJobSubject("acme", "widgets", 500, "completed");
    expect(job.startsWith(`${githubSubject("acme", "widgets", "job")}.`)).toBe(true);
  });
});

// `TestDedupeKeyNamesTheUpstreamEvent` in packages/envoy/internal/contracts reads the same rows:
// the stream's MsgId and every host's dedupe answer one question, so a key either side misjudges is
// a repeat one of them drops and the other does not, or a distinct event both lose.
describe("dedupeKeyNamesItsEvent", () => {
  test.each(dedupeKeys.keys.map((row) => [row.name, row.envelope, row.names] as const))(
    "%s",
    (_name, envelope, names) => {
      expect(dedupeKeyNamesItsEvent(envelope)).toBe(names);
    }
  );
});
