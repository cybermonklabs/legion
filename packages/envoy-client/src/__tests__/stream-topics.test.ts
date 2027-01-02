import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { controllerToken, legionControllerNoticeSubject } from "@legion/contracts";
import {
  controllerNoticeRole,
  reachesPrivateStreamSubject,
  registrationTopics,
  rememberedTopics,
  replayFollowedSubjects,
  STORED_TOPIC_KINDS,
} from "../stream-topics";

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
