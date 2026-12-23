import { describe, expect, test } from "bun:test";
import { claimProject, roleClaimKey, roleProject } from "./subject-project";

describe("a role name with a line terminator after its Legion token", () => {
  for (const role of ["legion-infra-\n", "legion-infra-\r", "legion-infra-\u2028"]) {
    test(JSON.stringify(role), () => {
      expect(roleProject(role)).toBe("INFRA");
      expect(claimProject(role, "")).toBe("INFRA");
      expect(claimProject(role, "PRIV")).toBeInstanceOf(Error);
      expect(roleClaimKey("INFRA", role)).toBe(role);
    });
  }
});
