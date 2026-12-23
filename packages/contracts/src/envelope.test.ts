import { describe, expect, test } from "bun:test";
import dedupeKeys from "../fixtures/dedupe-keys.json";
import { dedupeKeyNamesItsEvent, EnvelopeSchema } from "./envelope";
import {
  dispatchDocumentSubject,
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

  test("reads a role frame's holder epoch as a positive whole number, and an envelope without one as before", () => {
    const epoch = 1794992400000000;
    expect(EnvelopeSchema.parse(buildEnvelope({ holder_epoch: epoch })).holder_epoch).toBe(epoch);
    expect("holder_epoch" in EnvelopeSchema.parse(buildEnvelope({}))).toBe(false);
    for (const bad of [0, -1, 1.5]) {
      expect(EnvelopeSchema.safeParse(buildEnvelope({ holder_epoch: bad })).success).toBe(false);
    }
  });

  test("rejects malformed reply and sender fields", () => {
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

  test("accepts dispatch-repair source", () => {
    const item = EnvelopeSchema.parse(buildEnvelope({ source: "dispatch-repair" }));

    expect(item.source).toBe("dispatch-repair");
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
});

describe("whatsappSubject", () => {
  test("returns message topic", () => {
    expect(whatsappSubject("15551234567", "5551234567@s.whatsapp.net", "message")).toBe(
      "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message"
    );
  });
});

describe("sanitizeSubjectSegment", () => {
  test("replaces dots with underscores", () => {
    expect(sanitizeSubjectSegment("ci.yml")).toBe("ci_yml");
    expect(sanitizeSubjectSegment("v1.0.0")).toBe("v1_0_0");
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

  test("writes whitespace and wildcards in a file or an event as _", () => {
    expect(
      githubDefaultBranchWorkflowSubject("acme", "widgets", "my ci*.yml", "completed", "a>b")
    ).toBe("notifications.github.acme.widgets.default_branch.workflow.my_ci__yml.completed.a_b");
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
