import { describe, expect, test } from "bun:test";
import {
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS,
  type SchemaApi,
  SESSION_LIVE_WINDOW_MS,
  SLACK_POST_TEXT_MAX,
  zodSchemaApi,
} from "@legion/contracts";
import { namesMissing, namesWhole } from "@legion/test-fixtures/names-whole";
import { z } from "zod";
import { delivered } from "../../test/delivered";
import {
  envoyToolSpecs,
  keyTakenText,
  MessageMetadataSchema,
  messageMetadataShape,
  parseEnvoyToolArguments,
  publishConfirmationText,
  sendConfirmationText,
  sessionsOnMachine,
  toMessageMetadata,
} from "../tool-contract";
import { ToolInputError } from "../tool-input-errors";
import { createEnvoyClient, UNRESPONSIVE_RULE } from "../transport";

/** The grace the unresponsive rule names, in minutes, from the constant the Dispatch server
 *  refuses a claim take by: the rule's text must carry that number, and a change of the constant
 *  must change the text rather than leave it saying a number nothing enforces. */
const GRACE_MINUTES = ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS / 60_000;

test("tools that report session state carry the shared claim guidance and live window", () => {
  for (const name of ["envoy_send", "envoy_sessions", "envoy_role_get", "envoy_publish"]) {
    const description = envoyToolSpecs.find((tool) => tool.name === name)?.description;
    expect(description, name).toContain(UNRESPONSIVE_RULE);
    expect(description, name).toContain(`${SESSION_LIVE_WINDOW_MS / 60_000} minutes`);
    expect(namesMissing(description ?? "", ["live", "unresponsive", "gone"]), name).toEqual([]);
  }
});

test("subscription metadata offers current topic patterns, not retired ones", () => {
  const description =
    envoyToolSpecs.find((tool) => tool.name === "envoy_subscribe")?.description ?? "";
  expect(
    namesMissing(description, [
      "agent.<session_id>",
      "notifications.role.<role>",
      "github.<owner>.<repo>.pr.<n>.>",
      "opened",
      "synchronize",
      "closed",
      "merged",
      "merge_commit_sha",
      "merged_by",
      "head_sha",
      "<subject>.>",
      "workflow.<file>.<action>",
      "github.<owner>.<repo>.ci.>",
      "github.<owner>.<repo>.ci.<event>.<token>",
      "slack.<team>.<channel>.thread.<ts>.message|mention",
      "ghostwispr.<session>.<kind>",
      "whatsapp.<phone>.<jid>.<kind>",
      "envoy.exceptions.<original-topic>",
    ])
  ).toEqual([]);
  const pullRequestEntry = description
    .split("\n")
    .map((line) => line.split("`").filter((_, index) => index % 2 === 1))
    .find((tokens) => tokens.includes("github.<owner>.<repo>.pr.<n>.>"));
  expect(pullRequestEntry?.filter((token) => token.startsWith(".")).sort()).toEqual([
    ".checks",
    ".comment",
    ".mention",
    ".merge_state",
    ".review",
  ]);
  for (const retired of [
    "pr.<n>.check",
    "pr.<n>.ci",
    "pr.<n>.checks.settled",
    "pr.<n>.merged",
    "pr.<n>.closed",
    "workflow.<file>.<action>.branch.",
  ]) {
    expect(namesWhole(description, retired), retired).toBe(false);
  }
});

test("publish metadata names reserved topics and returned fields; send names its queue states", () => {
  const publish = envoyToolSpecs.find((tool) => tool.name === "envoy_publish")?.description ?? "";
  expect(
    namesMissing(publish, [
      "notifications.agent.",
      "notifications.dispatch.",
      "notifications.github.",
      "notifications.ci.",
      "notifications.legion.wake",
      "notifications.legion.<project>.wake",
      "notifications.legion.<project>.reports",
      "notifications.envoy.kept.",
      "notifications.envoy.resume.",
      "notifications.envoy.takeover.",
      "recipients",
      "recipients_connected",
      "kept_until",
    ])
  ).toEqual([]);
  const send = envoyToolSpecs.find((tool) => tool.name === "envoy_send")?.description ?? "";
  expect(
    namesMissing(send, ["stopped", "no_receiver", `${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`])
  ).toEqual([]);
});

test("a key conflict in each tool advises retrying the corresponding operation", () => {
  const conflict = {
    delivered: false as const,
    keyTaken: { eventId: "evt-alice", topic: "notifications.team.test", issuedAt: 7 },
  };
  const send = keyTakenText(conflict, "envoy_send");
  const publish = keyTakenText(conflict, "envoy_publish");
  expect(send).toMatch(/\b(?:re)?send\b/i);
  expect(send).toMatch(/\b(?:without|omit)\b[^.]*\bidempotency_key\b/i);
  expect(publish).toMatch(/\bpublish\b/i);
  expect(send).toContain(conflict.keyTaken.eventId);
  expect(publish).toContain(conflict.keyTaken.eventId);
});

describe("publishConfirmationText", () => {
  // The listener keeps a role message that no live session holds for one hour, and names the end
  // of that hour as kept_until. At that end it drops a copy no session took and sends the
  // publish's source session a message that names it (dispatch://INFRA-2846, R3). A listener of
  // an earlier release keeps for a time it does not name and sends no such message.
  test("a kept publish says until when it is kept", async () => {
    const keptUntil = Date.UTC(2026, 10, 15, 10, 30);
    const until = "2026-11-15T10:30:00.000Z";
    const lastSeen = Date.UTC(2026, 10, 15, 9, 20);
    const answers: Record<string, unknown>[] = [
      { kept: true, kept_reason: "unclaimed", kept_until: keptUntil },
      {
        kept: true,
        kept_reason: "holder_lapsed",
        kept_until: keptUntil,
        holder: "ses_reviewer",
        holder_state: "unresponsive",
        last_seen: lastSeen,
      },
      {
        kept: true,
        kept_reason: "holder_lapsed",
        kept_until: keptUntil,
        holder: "ses_merger",
        holder_state: "gone",
      },
      // A listener of an earlier release: kept, and no time named.
      { kept: true, kept_reason: "unclaimed" },
    ];
    const client = createEnvoyClient({
      baseUrl: "http://listener.test",
      fetch: async (_input, init) => {
        const body = JSON.parse(String(init?.body)) as { readonly topic: string };
        return new Response(
          JSON.stringify({
            event_id: "event-kept",
            source: "agent",
            source_event_id: "agent.ses_sender.event-kept",
            source_session: "ses_sender",
            topic: body.topic,
            dedupe_key: "agent.role.event-kept",
            issued_at: 3,
            payload_summary: "the worker is stalled",
            trace_id: "trace-kept",
            ...answers.shift(),
          }),
          { status: 202, headers: { "Content-Type": "application/json" } }
        );
      },
    });
    const publish = async (role: string) =>
      delivered(
        await client.publish({
          sourceSessionID: "ses_sender",
          topic: `notifications.role.${role}`,
          message: "the worker is stalled",
        })
      );
    const named = { senderNamed: true };

    // A role nobody claims: the line names kept_until as a UTC time, and says that a message
    // comes if no session takes the copy by then.
    const unclaimed = await publish("legion-architect");
    expect(unclaimed).toMatchObject({ kept: true, keptReason: "unclaimed", keptUntil });
    const withNotice = publishConfirmationText(unclaimed, named);
    expect(withNotice).toContain(until);
    expect(withNotice).toMatch(/\bexpiry notice\b/i);
    // A publish that named no session is sent no such message, so its line promises none.
    const unnamed = publishConfirmationText(unclaimed, { senderNamed: false });
    expect(unnamed).toContain(until);
    expect(unnamed).not.toMatch(/\bexpiry notice\b/i);
    expect(withNotice.startsWith(unnamed)).toBe(true);
    expect(withNotice.length).toBeGreaterThan(unnamed.length);

    // A holder that is unresponsive: the line names it and its state, and keeps the warning that
    // such a holder is not dead and that the sender starts no replacement for it.
    const unresponsive = await publish("reviewer");
    expect(unresponsive).toMatchObject({
      kept: true,
      keptReason: "holder_lapsed",
      keptUntil,
      holder: "ses_reviewer",
      holderState: "unresponsive",
      lastSeen,
    });
    const warned = publishConfirmationText(unresponsive, named);
    expect(warned).toContain(until);
    expect(warned).toMatch(/\bexpiry notice\b/i);
    expect(warned).toContain("ses_reviewer");
    expect(warned).toContain(UNRESPONSIVE_RULE);

    // A holder that is gone: named with its state, and with no warning, which is for an
    // unresponsive session alone.
    const gone = await publish("merger");
    expect(gone).toMatchObject({ keptReason: "holder_lapsed", holder: "ses_merger" });
    expect(gone.lastSeen).toBeUndefined();
    const goneText = publishConfirmationText(gone, named);
    expect(goneText).toContain("ses_merger");
    expect(goneText).toContain(until);
    expect(goneText).toMatch(/\bexpiry notice\b/i);
    expect(goneText).toContain("gone");
    expect(goneText).not.toContain(UNRESPONSIVE_RULE);

    // A listener of an earlier release names no time: the line says kept, with no time, and
    // promises neither a hand-over nor a message.
    const earlier = await publish("controller");
    expect(earlier).toMatchObject({ kept: true, keptReason: "unclaimed" });
    expect(earlier.keptUntil).toBeUndefined();
    const timeless = publishConfirmationText(earlier, named);
    expect(timeless).not.toContain(until);
    expect(timeless).not.toMatch(/\bexpiry notice\b|\bbefore expiry\b/i);
    const handover = unnamed.split(". ").at(-1) ?? "";
    const notice = withNotice.slice(unnamed.length).trim();
    expect(handover).not.toBe("");
    expect(notice).not.toBe("");
    expect(timeless).not.toContain(handover);
    expect(timeless).not.toContain(notice);
  });

  test("names the holder a delivered role message reached, and nothing else for a plain topic", () => {
    const plain = publishConfirmationText(
      { envelope: { event_id: "event-team", topic: "notifications.team.deploy-squad.all" } },
      { senderNamed: true }
    );
    const held = publishConfirmationText(
      {
        envelope: { event_id: "event-held", topic: "notifications.role.architect" },
        holder: "ses_architect",
      },
      { senderNamed: true }
    );
    expect(plain).toContain("event-team");
    expect(plain).not.toContain("ses_architect");
    expect(held).toContain("ses_architect");
  });
});

describe("sendConfirmationText", () => {
  const envelope = { event_id: "evt_1" };
  const connected = { state: "connected" } as const;

  test("names the recipient's state, and tells the sender an unresponsive one is not a failure", () => {
    const result = {
      ...connected,
      envelope,
      recipient: "ses_peer",
      confirmed: true,
      duplicate: false,
    };
    const live = sendConfirmationText({ ...result, recipientState: "live" });
    const unresponsive = sendConfirmationText({ ...result, recipientState: "unresponsive" });
    const unconfirmed = sendConfirmationText({
      ...result,
      recipientState: "unresponsive",
      confirmed: false,
    });
    expect(live).toContain("live");
    expect(live).not.toContain(UNRESPONSIVE_RULE);
    expect(unresponsive).toContain(UNRESPONSIVE_RULE);
    expect(unresponsive).toContain(`${GRACE_MINUTES} minutes`);
    expect(unresponsive).not.toMatch(/\brecipient unconfirmed\b/i);
    expect(unconfirmed).toMatch(/\brecipient unconfirmed\b/i);
    expect(unconfirmed).toContain(result.recipient);
    expect(unconfirmed).toContain(envelope.event_id);
    expect(unconfirmed).toContain(UNRESPONSIVE_RULE);
  });

  // The listener sends the recipient's last registration beside an unresponsive state, and a
  // sender deciding whether to wait reads how long the peer has been silent, not only that it is
  // (dispatch://INFRA-392, R7).
  test("reports the unresponsive recipient's last registration, not when it became unresponsive", () => {
    expect(
      sendConfirmationText({
        ...connected,
        envelope,
        recipient: "ses_peer",
        recipientState: "unresponsive",
        confirmed: true,
        lastSeen: 1_762_000_000_000,
        duplicate: false,
      })
    ).toMatch(/\bunresponsive, last seen 2025-11-01T12:26:40\.000Z\b/);
  });
});

describe("publishConfirmationText", () => {
  const envelope = { event_id: "evt_1", topic: "notifications.role.reviewer" };

  test("names a role publish's holder and the state the listener resolved it in", () => {
    const holder = "ses_holder";
    const named = { senderNamed: true };
    const reported = publishConfirmationText({ envelope, holder, holderState: "live" }, named);
    const omitted = publishConfirmationText({ envelope, holder }, named);
    expect(reported).toContain(holder);
    expect(reported).toContain("live");
    expect(omitted).toContain(holder);
    expect(omitted).not.toContain("live");
    const hidden = publishConfirmationText({ envelope }, named);
    expect(hidden).toContain(envelope.event_id);
    expect(hidden).toMatch(/\bstorage\b[^.]*\bnot confirmed\b/i);
    expect(hidden).not.toContain(holder);
  });
});

describe("envoy_send resend", () => {
  const key = "0f6c1e3a-7d2b-4c8e-9a51-3b7e2d4f6a80";

  test("takes the idempotency_key an unconfirmed send named", () => {
    expect(
      parseEnvoyToolArguments("send", { session_id: "ses_b", message: "hi", idempotency_key: key })
    ).toEqual({ session_id: "ses_b", message: "hi", idempotency_key: key });
  });

  test("refuses a key the listener would not store once", () => {
    for (const idempotency_key of ["retry-1", key.toUpperCase(), `${key}0`]) {
      expect(() =>
        parseEnvoyToolArguments("send", { session_id: "ses_b", message: "hi", idempotency_key })
      ).toThrow(ToolInputError);
    }
  });

  test("says a resend the listener already held stored no second copy", () => {
    const envelope = { event_id: "event-2" };
    const sent = {
      envelope,
      recipient: "ses_b",
      recipientState: "live",
      confirmed: true,
      state: "connected",
    } as const;
    const repeat = sendConfirmationText({ ...sent, duplicate: true });
    expect(repeat).not.toContain(envelope.event_id);
    expect(repeat).toMatch(/\b(?:no second copy|did not store another)\b/i);
    expect(sendConfirmationText({ ...sent, duplicate: false })).toContain(envelope.event_id);
  });

  test("a resend for a stopped target is queued once, and never says sent", () => {
    const text = sendConfirmationText({
      envelope: { event_id: "event-2" },
      recipient: "ses_b",
      recipientState: "live",
      confirmed: true,
      state: "stopped",
      lastSeen: Date.UTC(2026, 10, 2, 9, 15),
      duplicate: true,
    });

    expect(text).toStartWith("queued ");
    expect(text).toMatch(/\b(?:no second copy|did not store another)\b/i);
    expect(text).toContain("2026-11-02T09:15:00Z");
    expect(text).toContain(`${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`);
    // The one stored copy waits on a session that is not running, so the line says queued and
    // leaves out the event id of the copy this resend did not store.
    expect(text).not.toContain("sent");
    expect(text).not.toContain("event-2");
  });
});

describe("message metadata", () => {
  test("maps validated wire fields to the client input shape", () => {
    const metadata = MessageMetadataSchema.parse({
      in_reply_to: "event-before",
      supersedes: "event-obsolete",
      urgency: "blocking",
      expects_reply: "required",
      expires_at: 1_788_956_000_000,
    });

    expect(toMessageMetadata(metadata)).toEqual({
      inReplyTo: "event-before",
      supersedes: "event-obsolete",
      urgency: "blocking",
      expectsReply: "required",
      expiresAt: 1_788_956_000_000,
    });
  });

  test("rejects fractional metadata expiration", () => {
    const schema = z.object(messageMetadataShape(zodSchemaApi(z)) as z.ZodRawShape);

    expect(schema.safeParse({ expires_at: 1.5 }).success).toBe(false);
  });

  test("identifies an invalid metadata enum by field", () => {
    const parsed = MessageMetadataSchema.safeParse({ urgency: "urgent" });
    if (parsed.success) throw new Error("invalid urgency unexpectedly parsed");

    expect(parsed.error.issues).toEqual([
      expect.objectContaining({
        path: ["urgency"],
        message: 'Invalid option: expected one of "low"|"med"|"high"|"blocking"',
      }),
    ]);
  });

  // Oh My Pi's `pi.zod` facade drops a description attached before `.optional()` on an enum or
  // on a field widened to `unknown`, which real Zod renders identically, so only the call order
  // shows it: on that host `expects_reply` and `urgency` lost the only text that names their
  // values and their meaning.
  test("every described Envoy tool field describes last, the one order the OMP facade keeps", () => {
    type Recorder = {
      readonly calls: readonly string[];
      optional(): Recorder;
      nullable(): Recorder;
      describe(text: string): Recorder;
    };
    const node = (calls: readonly string[]): Recorder => ({
      calls,
      optional: () => node([...calls, "optional"]),
      nullable: () => node([...calls, "nullable"]),
      describe: () => node([...calls, "describe"]),
    });
    const leaf = () => node([]);
    const api: SchemaApi<Recorder> = {
      string: leaf,
      number: leaf,
      boolean: leaf,
      enum: leaf,
      literal: leaf,
      array: leaf,
      unknown: leaf,
      object: leaf,
      refineObject: leaf,
    };

    const described = envoyToolSpecs.flatMap((spec) =>
      Object.entries(spec.arguments(api) as Record<string, Recorder>)
        .filter(([, field]) => field.calls.includes("describe"))
        .map(([name, field]) => [`${spec.name}.${name}`, field.calls.at(-1)] as const)
    );

    expect(described.map(([name]) => name)).toContain("envoy_send.expects_reply");
    expect(described.filter(([, last]) => last !== "describe")).toEqual([]);
  });

  test("refuses an Envoy tool call once with every problem named", () => {
    const failure = (() => {
      try {
        parseEnvoyToolArguments("send", { session_id: "s1", expects_reply: "no", msg: "hi" });
        return undefined;
      } catch (error) {
        return error;
      }
    })();
    if (!(failure instanceof ToolInputError)) throw new Error("expected ToolInputError");
    expect(failure.problems).toEqual([
      "message is required (string)",
      'expects_reply must be one of false|optional|required; got "no"',
      'unknown field "msg"; allowed: session_id, message, in_reply_to, supersedes, urgency, expects_reply, expires_at, idempotency_key',
    ]);
    expect(failure.message).toContain("envoy_send was not called: 3 problems");
  });

  test("returns the typed arguments of a valid Envoy tool call", () => {
    expect(
      parseEnvoyToolArguments("publish", { topic: "t", message: "m", urgency: "high" })
    ).toEqual({ topic: "t", message: "m", urgency: "high" });
  });

  test("takes a Slack post's channel, optional thread and text within the listener's cap", () => {
    const message = { channel: "C00000000", text: "Filed as ACME-12." };
    expect(parseEnvoyToolArguments("slackPost", message)).toEqual(message);
    const reply = {
      channel: "C00000000",
      thread_ts: "1700000000.000100",
      text: "Filed as ACME-12.",
    };
    expect(parseEnvoyToolArguments("slackPost", reply)).toEqual(reply);
    const failure = (() => {
      try {
        parseEnvoyToolArguments("slackPost", {
          channel: "C00000000",
          text: "a".repeat(SLACK_POST_TEXT_MAX + 1),
        });
        return undefined;
      } catch (error) {
        return error;
      }
    })();
    if (!(failure instanceof ToolInputError)) throw new Error("expected ToolInputError");
    expect(failure.problems).toEqual([
      `text is 1 characters over the ${SLACK_POST_TEXT_MAX}-character limit (${SLACK_POST_TEXT_MAX + 1}/${SLACK_POST_TEXT_MAX})`,
    ]);
    expect(failure.message).toContain("slack_post was not called: 1 problem");
  });
});

describe("sessionsOnMachine", () => {
  const session = (id: string, machineID: string, host: string) => ({
    session_id: id,
    machine_id: machineID,
    host,
    dir: "/work",
    port: 0,
    title: "",
    topics: [],
    roles: [],
    capabilities: [],
    self_subscribed: true,
    state: "live" as const,
  });
  const onHub = session("ses_on_hub", "envoy-hub", "gke-node-7");
  const onDevbox = session("ses_on_devbox", "devbox", "devbox");
  const sessions = [onHub, onDevbox];

  test("finds a session by the machine it runs on and by the listener it registered through", () => {
    expect(sessionsOnMachine(sessions, "envoy-hub")).toEqual([onHub]);
    expect(sessionsOnMachine(sessions, "gke-node-7")).toEqual([onHub]);
    expect(sessionsOnMachine(sessions, "devbox")).toEqual([onDevbox]);
    expect(sessionsOnMachine(sessions, "other")).toEqual([]);
  });

  test("no filter lists every session", () => {
    expect(sessionsOnMachine(sessions, undefined)).toEqual(sessions);
    expect(sessionsOnMachine(sessions, "")).toEqual(sessions);
  });

  test("finds a session by the machine label its launch named, and still by its host and listener", () => {
    const inPod = {
      ...session("ses_in_pod", "gke", "example-pod-a"),
      machine_label: "example-devpods",
    };
    const all = [...sessions, inPod];

    expect(sessionsOnMachine(all, "example-devpods")).toEqual([inPod]);
    expect(sessionsOnMachine(all, "example-pod-a")).toEqual([inPod]);
    expect(sessionsOnMachine(all, "gke")).toEqual([inPod]);
    expect(sessionsOnMachine(all, "devbox")).toEqual([onDevbox]);
  });

  test("a session an earlier listener reported with no host still matches its listener", () => {
    const hostless = {
      session_id: "ses_old",
      machine_id: "devbox",
      dir: "/work",
      port: 0,
      title: "",
      topics: [],
      roles: [],
      capabilities: [],
      self_subscribed: true,
      state: "live" as const,
    };

    expect(sessionsOnMachine([hostless], "devbox")).toEqual([hostless]);
    expect(sessionsOnMachine([hostless], "gke-node-7")).toEqual([]);
  });
});

describe("sendConfirmationText for a state", () => {
  const connected = {
    envelope: { event_id: "evt_01" },
    recipient: "ses_target",
    recipientState: "live",
    confirmed: true,
    state: "connected",
    duplicate: false,
  } as const;
  // 2026-11-02T09:15:00Z, as the listener sends it: unix milliseconds.
  const lastSeen = Date.UTC(2026, 10, 2, 9, 15);

  test("a connected target is sent to with its registry state, as before the state existed", () => {
    const confirmed = sendConfirmationText(connected);
    const unconfirmed = sendConfirmationText({ ...connected, confirmed: false });
    expect(confirmed).toContain(connected.recipientState);
    expect(unconfirmed.startsWith(confirmed)).toBe(true);
    expect(unconfirmed.length).toBeGreaterThan(confirmed.length);
    expect(confirmed).not.toMatch(/\brecipient unconfirmed\b/i);
    expect(unconfirmed).toMatch(/\brecipient unconfirmed\b/i);
  });

  test("a stopped target is queued, with when it was last seen as a UTC instant", () => {
    const text = sendConfirmationText({ ...connected, state: "stopped", lastSeen });

    expect(text).toStartWith("queued ");
    expect(text).toContain("2026-11-02T09:15:00Z");
    expect(text).toContain(connected.envelope.event_id);
    expect(text).toContain(connected.recipient);
    expect(text).toMatch(/\baccepts? messages\b/i);
    expect(text).toContain(`${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`);
    // A model that reads "sent" waits for an answer from a session that is not running, so the
    // queued line says nothing of the kind.
    expect(text).not.toContain("sent");
  });

  // The probe wins over the registry's age: an entry whose plugin is gone answers stopped with
  // `recipient_state` still live or unresponsive, and one past the gone horizon with a record
  // answers gone. Either way the line is the queued one.
  test("a stopped target is queued whatever its registry state", () => {
    for (const recipientState of ["live", "unresponsive", "gone"] as const) {
      const text = sendConfirmationText({
        ...connected,
        recipientState,
        state: "stopped",
        lastSeen,
      });

      expect(text).toMatch(/^queued \S+ for /);
      expect(text).not.toContain("sent");
      expect(text).not.toContain(recipientState);
    }
  });

  test("a stopped target the listener gives no last seen for is still queued", () => {
    const text = sendConfirmationText({ ...connected, state: "stopped" });

    expect(text).toStartWith("queued ");
    expect(text).toContain(connected.envelope.event_id);
    expect(text).toContain(connected.recipient);
    expect(text).not.toContain("2026-11-02T09:15:00Z");
    expect(text).not.toContain("sent");
  });

  // A Claude Code terminal with no mod runs and holds its relay subject, but nothing writes a
  // message into its conversation. The listener answers no_receiver and names no registry state,
  // and the line must not call that session live (dispatch://INFRA-3589, R12).
  const noReceiver = {
    envelope: { event_id: "evt_01" },
    recipient: "ses_target",
    confirmed: true,
    state: "no_receiver",
    duplicate: false,
  } as const;

  test("a target with no conversation receiver is queued, and the line never says live", () => {
    const text = sendConfirmationText(noReceiver);

    expect(text).toStartWith("queued ");
    expect(text).toContain(noReceiver.recipient);
    expect(text).toContain(noReceiver.envelope.event_id);
    expect(text).toContain(`${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`);
    expect(text).not.toContain("live");
    expect(text).not.toContain("sent");
  });

  test("a resend to a target with no conversation receiver is queued once, and never says live", () => {
    const text = sendConfirmationText({ ...noReceiver, duplicate: true });

    expect(text).toStartWith("queued ");
    expect(text).toMatch(/\b(?:no second copy|did not store another)\b/i);
    expect(text).toContain(`${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`);
    expect(text).not.toContain("live");
    expect(text).not.toContain("evt_01");
  });
});

describe("publishConfirmationText counts", () => {
  const envelope = { event_id: "evt_02", topic: "notifications.team.deploy-squad.all" };
  const named = { senderNamed: true };

  test("counts other subscribers and the ones with a live registration", () => {
    const text = publishConfirmationText(
      { envelope, recipients: 3, recipientsConnected: 2 },
      named
    );

    expect(text).toMatch(/\b3\b.*\b2 live registrations\b/i);
  });

  test.each([0, 1])("reports one recipient and %i live registrations", (recipientsConnected) => {
    const text = publishConfirmationText({ envelope, recipients: 1, recipientsConnected }, named);
    expect(text).toMatch(/\b1 other session\b/);
    expect(text).toMatch(new RegExp(`\\b${recipientsConnected} live registrations?\\b`, "i"));
  });

  test("a count of none says the message reached nobody, and names the topic", () => {
    const text = publishConfirmationText(
      { envelope, recipients: 0, recipientsConnected: 0 },
      named
    );

    expect(text).toContain(envelope.event_id);
    expect(text).toContain(envelope.topic);
    expect(text).toMatch(/\bno other session\b[^\n]*\bnone gets\b/i);
  });
});
