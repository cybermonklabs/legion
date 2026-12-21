// What the rows of verification.e2e.ts and the target row's implementation
// (verification-targets.ts) share: the repository and the heads its pull request moves through,
// the spec the checks serve, the session of each role that records a result, and the seeding of an
// issue and of its pull request's head.
import {
  createIssue,
  createProject,
  putIssueRoleHolders,
  putProjectDefaultRepository,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";

// A result is compared with the head of the pull request Dispatch holds for the check's
// issue. The browser harness runs with NATS disabled, so no `pull_request` envelope can reach
// the server to teach it that head; the record route's own read-through does it instead
// (`readThroughPullRequests`), asking the fake GitHub which pull requests name the result's
// commit and storing that pull request's head. Re-seeding the fake with a later head and
// recording another result moves the head exactly as a push does, which is how a row of
// verification.e2e.ts leaves a result behind at a commit the head has moved past.
export const repository = "acme/widgets";
export const firstHead = "1".repeat(40);
export const secondHead = "2".repeat(40);

/** The spec the checks serve. A `serves` pointer is refused unless it names a block that
 *  exists, so the requirements are written with the issue, before any check points at one. */
export const spec = `:::requirement{#r1}
Every check of the Verification document is listed.
:::

:::requirement{#r2}
A check says whether a pass of it stands.
:::
`;

/** The session of each role a result of these rows is recorded as, one session for each role.
 *  Dispatch stores the role the recording session holds on the issue, as the project's Legion
 *  daemon published it, so `seedIssue` gives each session its role before any result is
 *  recorded. */
export const tester = {
  actor: { id: "e2e-tester", kind: "session" as const },
  as: "agent" as const,
};
export const reviewer = {
  actor: { id: "e2e-reviewer", kind: "session" as const },
  as: "agent" as const,
};

/** Seeds the project and its default repository, the issue and its spec, the sessions that hold
 *  its tester and reviewer roles, and the pull request the results are measured against, whose
 *  head is `head` and whose title attributes it to the issue. */
export async function seedIssue(title: string, head: string) {
  await createProject({ key: "VER", name: "Verification" });
  await putProjectDefaultRepository("VER", repository);
  const issue = await createIssue({ project: "VER", spec, title });
  await putIssueRoleHolders(issue.key, [
    { role: "tester", session: tester.actor.id },
    { role: "reviewer", session: reviewer.actor.id },
  ]);
  await seedPullRequestHead(issue.key, head);
  return issue;
}

/** Has the fake GitHub answer that the issue `issueKey`'s pull request 7 is open at `head`: the
 *  next result recorded at `head` reads through to it and stores that head, as a push does. */
export async function seedPullRequestHead(issueKey: string, head: string): Promise<void> {
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [head]: [7] },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: head, state: "open", title: `${issueKey} the tab` } },
    },
  });
}
