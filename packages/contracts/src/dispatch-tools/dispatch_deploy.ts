import { COMMIT_ID_RULE_WORDS } from "../dispatch-tools-constants";
import { type DispatchToolSpec, deployProblem } from "./shared";

export function dispatch_deploy() {
  return {
    name: "dispatch_deploy",
    order: 3300,
    example: {
      repo: "acme/widgets",
      program: "worker",
      commit: "1111111111111111111111111111111111111111",
    },
    description:
      "Record a deployed program's build. Use a credential without a project restriction. " +
      "Dispatch records the writer from that credential. " +
      "For a new record, Dispatch refuses if GitHub confirms the commit is absent. A failed GitHub read does not block recording. " +
      "Recording the current commit again leaves the deployment and its time unchanged. " +
      "DEPLOY_NOT_NEWEST names the current build when you report a different build with an older time. " +
      "It names none where the repository's deploys are closed to you; then ask the program's configured recorder.",
    arguments: (z) => ({
      repo: z.string().describe("The deployed repository, owner/repo."),
      program: z
        .string()
        .describe("The deployed program, 1 to 64 lowercase letters, digits or hyphens."),
      commit: z.string().describe(`The deployed build, ${COMMIT_ID_RULE_WORDS}.`),
      deployed_at: z
        .string()
        .describe(
          "Deployment time in RFC 3339 format. Omit to use the server's clock. The time cannot be more than five minutes ahead."
        )
        .optional(),
      url: z.string().describe("The deployment's URL, if it has one.").optional(),
      json: z.boolean().describe("Print the full response as JSON.").optional(),
    }),
    validation: {
      check: (value) => deployProblem(value) === undefined,
      message: "Name repo, program and commit.",
      refusal: (value) => deployProblem(value) ?? "Name repo, program and commit.",
    },
  } as const satisfies DispatchToolSpec;
}
