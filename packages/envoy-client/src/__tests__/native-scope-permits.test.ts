import { expect } from "bun:test";
import {
  type ProjectVisibility,
  scopePermits,
  tokenAnswerScopePermits,
} from "@legion/contracts/envoy-native";
import vectors from "../../../contracts/fixtures/envoy-native/scope-permits.json";
import { otherTest as test } from "../../test/native/row-kinds";

// Go's native.ScopePermits runs these same rows, so the TypeScript and Go libraries cannot judge a
// copy apart and give it to a host under one and not the other.
for (const copy of vectors.copies) {
  test(`ScopePermits: ${copy.name}`, () => {
    const origin = [
      copy.origin_project,
      copy.origin_subject,
      copy.origin_visibility as ProjectVisibility,
    ] as const;
    expect(
      scopePermits(copy.scope, copy.read_only, copy.approve_only, copy.projects, ...origin)
    ).toBe(copy.permitted);
    expect(
      tokenAnswerScopePermits(
        {
          admission_profile: "native",
          admission_profile_version: "1",
          scope: copy.scope,
          read_only: copy.read_only,
          approve_only: copy.approve_only,
          projects: copy.projects,
        },
        ...origin
      )
    ).toBe(copy.permitted);
  });
}
