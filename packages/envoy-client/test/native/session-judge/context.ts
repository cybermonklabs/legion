import {
  type CanonicalScope,
  encodeRoleRequestAuthority,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";

export const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
export const KEPT = "ACME";
export const SEEN = "BETA";
export const HIDDEN = "CORE";

/** @internal The rights available to a caller of the order bench. */
export const RIGHTS = [[KEPT], [KEPT, SEEN], [KEPT, SEEN, HIDDEN]].map((projects) => {
  const scope: CanonicalScope = {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects,
    binding_generation: 0,
    on_behalf_of: "person:someone",
  };
  return {
    scope,
    projects,
    authority: encodeRoleRequestAuthority({ scope }),
    context: tokenAnswerContextId(scope, SESSION),
  };
});

export function rightsAt(level: number) {
  const rights = RIGHTS[level];
  if (rights === undefined) throw new Error(`no rights ${level}`);
  return rights;
}

export function sees(level: number, project: string): boolean {
  return rightsAt(level).projects.includes(project);
}

/** @internal The names under which other programs write to this session and to its subagents. No list shows them. */
export const isOwnName = (topic: string): boolean =>
  topic === `notifications.agent.${SESSION}` ||
  topic.startsWith(`notifications.agent.subagent~${SESSION}~`);
