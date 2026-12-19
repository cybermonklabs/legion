/** The one seed of every row of the pill page check (`e2e/pill-shapes.e2e.ts`, `seedPillPages`),
 *  and the names it writes that the rows look for on the pages. */
import { listedSession, seedUnreadReply, setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createPriority,
  createProject,
  createProjectDocument,
  getArchitecture,
  patchIssue,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { writePullRequestHead } from "./pull-request-heads";
import { expect } from "./test";

/** The project every page of the seed is in. */
export const PROJECT = "CORE";

/** The fake GitHub's two repositories, which no other spec reads: the server remembers which
 *  installation covers a repository it has read, and keeps a GitHub answer for 15 s whatever the
 *  reset does (`e2e/github-checks.e2e.ts`). */
const ARCHITECTURE_REPOSITORY = "acme/pill-shapes-architecture";
export const PULL_REPOSITORY = "acme/pill-shapes";
export const PULL_NUMBER = 7;
const PULL_URL = `https://github.com/${PULL_REPOSITORY}/pull/${PULL_NUMBER}`;
const PULL_HEAD = "7".repeat(40);

/** The component model: the panel the issue is attached to, an external component, which the
 *  Architecture page marks, and the legacy component the second import retires. */
const MODEL = {
  "github.md": "---\ntitle: GitHub\nexternal: true\n---\nThe forge.\n",
  "panel.md": "---\ntitle: Panel\n---\nThe panel of properties.\n",
};
const LEGACY = { "legacy.md": "---\ntitle: Legacy\n---\nThe panel before this one.\n" };

/** The issue's title, whose first word the search palette is asked for. */
export const TITLE = "Brigantine pills on every page";
export const SEARCH_TERM = "brigantine";

/** The priority alice owns, which the issue advances: its page's header draws the Owner chip and
 *  its work table the issue's row. */
const PRIORITY_TITLE = "Pills hold one shape";

/** The question an agent asks on the issue, which waits on alice, the issue's assignee. */
const QUESTION = "Which shape does the waiting mark take?";
export const asAgent = {
  actor: { id: "pill-shapes-agent", kind: "session" as const },
  as: "agent" as const,
};

/** The typed block of the project document, as `e2e/typed-blocks.e2e.ts` writes one. */
const CALLOUT = ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n';

/** The live sessions: the one whose reply alice has not read, and the one whose thread row 6
 *  scrolls. Their ids are UUIDs, which Dispatch's agent routes take. */
const REPLYING_SESSION = "01a0e0c1-0000-7000-8000-000000007677";
export const READ_SESSION = "01a0e0c1-0000-7000-8000-000000007678";

/** What `seedPillPages` wrote. */
export interface PillSeed {
  readonly askId: string;
  readonly documentName: string;
  readonly documentSlug: string;
  readonly key: string;
  readonly priorityId: string;
}

/** The fake GitHub's two repositories, the model holding `files`. `seedFakeGithub` replaces
 *  every repository it serves, so the second import's seed writes both again. */
async function seedRepositories(files: Record<string, string>): Promise<void> {
  await seedFakeGithub({
    [ARCHITECTURE_REPOSITORY]: { contents: "read", files, installation_id: 7677 },
    [PULL_REPOSITORY]: {
      check_runs: {
        [PULL_HEAD]: [
          {
            check_suite_id: 76,
            conclusion: "success",
            id: 7677,
            name: "lint",
            status: "completed",
          },
        ],
      },
      contents: "read",
      installation_id: 7678,
      pull_requests: "read",
      pulls: { [PULL_NUMBER]: { head_sha: PULL_HEAD, state: "open", title: "The pills' shapes" } },
      workflow_runs: {
        [PULL_HEAD]: [{ check_suite_id: 76, event: "pull_request", id: 7676, name: "CI" }],
      },
    },
  });
}

/**
 * The one seed of every row, written through `e2e/api.ts`: CORE with its component model
 * imported from the fake GitHub; a priority alice owns; an issue of CORE in progress, assigned to
 * alice, advancing that priority, with two labels, the panel and the legacy component, and a link
 * to an open pull request the fake GitHub serves, which `pull_request_heads` attributes to the
 * issue too, so the header links it; a second import that retires the legacy component; a
 * question an agent asks on the issue, which waits on alice; a project document holding a typed
 * block with a kind; and a live session's reply alice has not read.
 */
export async function seedPillPages(): Promise<PillSeed> {
  await createProject({ key: PROJECT, name: "Core" });
  await seedRepositories({ ...MODEL, ...LEGACY });
  await putArchitectureSource(PROJECT, { branch: "main", repo: ARCHITECTURE_REPOSITORY });
  const imported = await syncArchitectureSource(PROJECT, ARCHITECTURE_REPOSITORY);
  expect(imported.last_error, "the component model did not import").toBeNull();

  const priority = await createPriority({ owner: "alice", title: PRIORITY_TITLE });
  const issue = await createIssue({ project: PROJECT, title: TITLE });
  await patchIssue(issue.key, {
    advances: [priority.id],
    assignee: "alice",
    components: { ids: ["panel", "legacy"], mode: "explicit" },
    external_links: [{ kind: "github_pr", url: PULL_URL }],
    labels: ["pills", "shapes"],
    status: "in_progress",
  });
  await writePullRequestHead({
    event: "2026-11-10T10:00:00Z",
    issue: issue.key,
    number: PULL_NUMBER,
    state: "open",
    url: PULL_URL,
  });

  // The second import drops the legacy component, so the issue points at a retired one: the
  // Architecture page draws its toggle (row 8) and Details the retired component.
  await seedRepositories(MODEL);
  const reimported = await syncArchitectureSource(PROJECT, ARCHITECTURE_REPOSITORY);
  expect(reimported.last_error, "the second import of the model failed").toBeNull();
  expect(
    (await getArchitecture(PROJECT)).totals.retired_links,
    "the second import retired no component the issue points at"
  ).toBe(1);

  const ask = await createAsk(issue.key, { question: QUESTION }, asAgent);
  const document = await createProjectDocument(PROJECT, { content: CALLOUT, name: "Typed blocks" });
  await setLiveSessions([listedSession(REPLYING_SESSION, "Planner")]);
  await seedUnreadReply(REPLYING_SESSION);
  return {
    askId: ask.id,
    documentName: document.artifact.name,
    documentSlug: document.artifact.slug,
    key: issue.key,
    priorityId: priority.id,
  };
}
