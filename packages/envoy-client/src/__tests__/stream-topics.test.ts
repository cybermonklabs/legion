import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import {
  controllerToken,
  legionControllerNoticeSubject,
  uncapturedTopicWarning,
} from "@legion/contracts";
import { wishesOnRelay } from "../host/session-mail-news";
import {
  controllerNoticeRole,
  reachesPrivateStreamSubject,
  registrationTopics,
  rememberedTopics,
  replayFollowedSubjects,
  STORED_TOPIC_KINDS,
  warningsForNamedTopics,
} from "../stream-topics";
import { taskSubagentAddress } from "../task-subagent-address";

// If this test fails because it is brittle, delete it.
test("each stored kind is a unique lowercase token", () => {
  expect(STORED_TOPIC_KINDS.length).toBeGreaterThan(0);
  expect(new Set(STORED_TOPIC_KINDS).size).toBe(STORED_TOPIC_KINDS.length);
  for (const kind of STORED_TOPIC_KINDS) {
    expect(kind, kind).toMatch(/^[a-z]+$/);
  }
});

describe("a controller notice lane", () => {
  test("names the role token its project's controller holds, as contracts mints it", () => {
    expect(controllerNoticeRole(legionControllerNoticeSubject("acme"))).toBe(
      controllerToken("acme")
    );
    expect(controllerNoticeRole("notifications.legion.ACME.controller")).toBe(
      "legion-ACME-controller"
    );
  });

  test("is one literal subject: no wildcard, no empty project, no issue notice", () => {
    expect(controllerNoticeRole("notifications.legion.*.controller")).toBeUndefined();
    expect(controllerNoticeRole("notifications.legion.>")).toBeUndefined();
    expect(controllerNoticeRole("notifications.legion..controller")).toBeUndefined();
    expect(controllerNoticeRole("notifications.legion.controller")).toBeUndefined();
    expect(controllerNoticeRole("notifications.legion.acme.LEGION-7")).toBeUndefined();
    expect(controllerNoticeRole("notifications.legion.acme.sub.controller")).toBeUndefined();
    expect(controllerNoticeRole("notifications.agent.ses_a")).toBeUndefined();
  });
});

const SHARED_CASES = resolve(
  import.meta.dir,
  "../../../envoy/internal/bus/testdata/private-stream-subjects.json"
);

interface SharedCase {
  readonly sessionID: string;
  readonly topic: string;
  readonly roles?: readonly string[];
  readonly want: boolean;
}

test("a topic reaching a private stream subject is the listener's rule, case for case", () => {
  const cases: SharedCase[] = JSON.parse(readFileSync(SHARED_CASES, "utf8"));
  expect(cases.length).toBeGreaterThanOrEqual(37);
  for (const { sessionID, topic, roles = [], want } of cases) {
    expect({
      topic,
      roles,
      reaches: reachesPrivateStreamSubject(`notifications.agent.${sessionID}`, topic, roles),
    }).toEqual({ topic, roles, reaches: want });
  }
});

describe("the subjects a restore follows again", () => {
  const ISSUE = "notifications.dispatch.issue.DSP-1.>";

  test("are the session's own agent subject and its topics, never a role's", () => {
    const followed = replayFollowedSubjects(
      "notifications.agent.ses-1",
      [
        ISSUE,
        "notifications.role.reviewer",
        "notifications.agent.ses-parent",
        "notifications.agent.ses-1",
        "notifications.legion.acme.controller",
        ISSUE,
        "team.deploys",
      ],
      (topic) => topic === "notifications.legion.acme.controller"
    );

    expect(followed).toEqual(["notifications.agent.ses-1", ISSUE, "team.deploys"]);
    expect(replayFollowedSubjects("notifications.agent.ses-1", [])).toEqual([
      "notifications.agent.ses-1",
    ]);
  });

  test("are the persisted topics but agent subjects and role lanes", () => {
    expect(
      rememberedTopics([
        "notifications.agent.ses-1",
        "notifications.agent.ses-parent",
        "notifications.role.reviewer",
        ISSUE,
        "team.deploys",
      ])
    ).toEqual([ISSUE, "team.deploys"]);
    expect(rememberedTopics(undefined)).toEqual([]);
    expect(rememberedTopics([])).toEqual([]);
  });
});

describe("the topics a registration carries", () => {
  const OWN = "notifications.agent.ses-1";

  test("are the session's own subject and every topic the listener would store for it", () => {
    expect(
      registrationTopics(OWN, [
        "notifications.team.deploys",
        OWN,
        "notifications.dispatch.issue.DSP-1.>",
        "notifications.role.reviewer",
        "team.deploys",
        "notifications.team.deploys",
      ])
    ).toEqual([
      OWN,
      "notifications.team.deploys",
      "notifications.dispatch.issue.DSP-1.>",
      "notifications.role.reviewer",
      "team.deploys",
    ]);
  });

  test("keep a topic no stream subject this build compiles captures: the listener judges it", () => {
    expect(
      registrationTopics(OWN, [
        "notifications.x.y",
        "notifications.x.>",
        "notifications.team",
        "notifications.lxspec.probe.all",
      ])
    ).toEqual([
      OWN,
      "notifications.x.y",
      "notifications.x.>",
      "notifications.team",
      "notifications.lxspec.probe.all",
    ]);
  });

  test("leave out a private stream subject that is not this session's, the role's lane apart", () => {
    const lane = legionControllerNoticeSubject("acme");
    expect(
      registrationTopics(OWN, ["notifications.agent.ses-other", lane, "notifications.agent.*"])
    ).toEqual([OWN]);
    expect(registrationTopics(OWN, [lane], [controllerToken("acme")])).toEqual([OWN, lane]);
  });
});

describe("the warnings a subscribe tool shows", () => {
  const session = "ses-1";
  const base = uncapturedTopicWarning("notifications.y.z", session);
  const named = uncapturedTopicWarning("notifications.lxspec.probe", session);
  const followed = uncapturedTopicWarning("notifications.team", session);
  const privateSubject =
    "notifications.agent.ses-other was not registered: it reaches a private stream subject";
  const pull = "notifications.github.acme.widgets.pr.7";
  const lifecycle = `${pull} carries only the pull request's own events (opened, synchronize, closed and its other actions): subscribe to ${pull}.> for its reviews, comments, mentions and checks as well`;
  const issue = "notifications.dispatch.issue.INFRA-12.>";
  const oldIssue = `${issue} is the old form of notifications.dispatch.issue.INFRA.INFRA-12.>; register notifications.dispatch.issue.INFRA.INFRA-12.>`;
  const unwired =
    "no GitHub event for acme/widgets in the stream's retention window; is the App installed there?";
  const starting = `consumer for ${session} is still starting: its create was sent and brought no answer yet. Its messages from stream sequence 9 on follow once the server has made it.`;
  const answered = (...warnings: string[]) => ({ session_id: session, warnings });

  test("leave out the uncaptured-topic warning of a topic the caller did not name", () => {
    expect(
      warningsForNamedTopics(answered(base, named, followed), [
        "notifications.y.z.>",
        "notifications.lxspec.probe",
      ])
    ).toEqual([named]);
  });

  test("show the warning of a base the caller named itself, and a warning that names no topic", () => {
    expect(warningsForNamedTopics(answered(base), ["notifications.y.z"])).toEqual([base]);
    expect(
      warningsForNamedTopics(answered(privateSubject, starting), ["notifications.agent.ses-other"])
    ).toEqual([privateSubject, starting]);
    expect(warningsForNamedTopics({}, ["notifications.y.z.>"])).toEqual([]);
  });

  test("show no warning of a topic or a repository that only an earlier call named", () => {
    expect(
      warningsForNamedTopics(answered(lifecycle, oldIssue, unwired, followed, starting), [
        "team.deploys",
      ])
    ).toEqual([starting]);
  });

  test("show each warning of a topic or a repository that the call named, in either spelling", () => {
    const warned = answered(lifecycle, oldIssue, unwired);
    expect(warningsForNamedTopics(warned, ["github.acme.widgets.pr.7"])).toEqual([
      lifecycle,
      unwired,
    ]);
    expect(warningsForNamedTopics(warned, [issue])).toEqual([oldIssue]);
  });

  test("show a GitHub wiring check failure only to a call for that repository", () => {
    const unavailable = "could not verify GitHub wiring for acme/widgets: request timed out";
    expect(warningsForNamedTopics(answered(unavailable), ["team.deploys"])).toEqual([]);
    expect(warningsForNamedTopics(answered(unavailable), [pull])).toEqual([unavailable]);
  });

  test("match the listener's repository keys for dotted names and terminal kinds", () => {
    const tools =
      "no GitHub event for acme/widgets_tools in the stream's retention window; is the App installed there?";
    const body = "could not verify GitHub wiring for acme/widgets_body: request timed out";
    const warned = answered(unwired, tools, body);
    expect(warningsForNamedTopics(warned, ["github.acme.widgets.tools.pr.7"])).toEqual([tools]);
    expect(warningsForNamedTopics(warned, ["github.acme.widgets.body.pr.7"])).toEqual([body]);
    expect(warningsForNamedTopics(warned, ["github.acme.widgets.body"])).toEqual([unwired]);
  });

  test("read a wildcard's repository from the base that the call registers beside it", () => {
    const body =
      "no GitHub event for acme/widgets_body in the stream's retention window; is the App installed there?";
    const warned = answered(unwired, body);
    expect(warningsForNamedTopics(warned, ["github.acme.widgets.body.>"])).toEqual([unwired]);
    expect(warningsForNamedTopics(warned, ["github.acme.widgets.readiness.>"])).toEqual([unwired]);
    expect(warningsForNamedTopics(warned, ["github.acme.widgets.>"])).toEqual([unwired]);
  });

  test("keep a colon in a warned topic, but not the colon that separates a GitHub warning", () => {
    const probe = "notifications.lxspec.probe:";
    const github = "notifications.github.acme.widgets.tools:";
    const uncaptured = uncapturedTopicWarning(probe, session);
    const misspelled = `${github}: "tools:" after acme/widgets is not a GitHub topic kind (pr), and a dot in a repository name is written "_"`;
    const warned = answered(uncaptured, misspelled);
    expect(warningsForNamedTopics(warned, [probe, github])).toEqual([uncaptured, misspelled]);
    expect(
      warningsForNamedTopics(warned, [
        "notifications.lxspec.probe",
        "notifications.github.acme.widgets.tools",
      ])
    ).toEqual([]);
  });

  test("match a short listener refusal to the canonical topic", () => {
    const refusal =
      "team.deploys was not registered: the consumer filter carries only topics that begin with notifications.";
    expect(
      warningsForNamedTopics({ session_id: session, warnings: [refusal] }, [
        "notifications.team.deploys",
      ])
    ).toEqual([refusal]);
  });

  test("never show the old-form notice of a task subagent's address, which the plugin registers itself", () => {
    const address = taskSubagentAddress(session, "child");
    if (address === undefined) throw new Error("the child has no address");
    const child = `notifications.agent.${address}`;
    const notice = `${child} is the old form of notifications.agent.*.${address}; register notifications.agent.*.${address}`;
    expect(warningsForNamedTopics(answered(notice), [child])).toEqual([]);
    expect(wishesOnRelay([child], () => false, [notice]).lines).toEqual([]);
  });
});
