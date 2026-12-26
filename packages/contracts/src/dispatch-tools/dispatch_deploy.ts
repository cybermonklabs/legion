import { COMMIT_ID_RULE_WORDS } from "../dispatch-tools-constants";
import { type DispatchToolSpec, deployProblem } from "./shared";

export const dispatch_deploy = {
  name: "dispatch_deploy",
  order: 3300,
  example: {
    repo: "acme/widgets",
    program: "worker",
    commit: "1111111111111111111111111111111111111111",
  },
  description:
    "Record a deployed program's build. Dispatch records the credential's writer; the body cannot choose one. A repeat of the current commit changes nothing, including its time. An older time at another commit is DEPLOY_NOT_NEWEST and names the current build. The repository must hold the commit. A project-scoped credential cannot write a deployment-wide fact. --dry-run checks the arguments and sends nothing; --json prints the complete wire answer.",
  arguments: (z) => ({
    repo: z.string().describe("The deployed repository, owner/repo."),
    program: z
      .string()
      .describe("The deployed program, 1 to 64 lowercase letters, digits or hyphens."),
    commit: z.string().describe(`The deployed build, ${COMMIT_ID_RULE_WORDS}.`),
    deployed_at: z
      .string()
      .describe(
        "The deployment time in RFC3339. Omit it for the server's clock; a time over five minutes ahead is refused."
      )
      .optional(),
    url: z.string().describe("The deployment's URL, if it has one.").optional(),
    json: z.boolean().describe("Print the complete wire answer as JSON.").optional(),
  }),
  validation: {
    check: (value) => deployProblem(value) === undefined,
    message: "Name repo, program and commit.",
    refusal: (value) => deployProblem(value) ?? "Name repo, program and commit.",
  },
} as const satisfies DispatchToolSpec;
