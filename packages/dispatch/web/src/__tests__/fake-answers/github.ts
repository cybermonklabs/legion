/**
 * Answers of the GitHub proxy (`GET /api/github/rest/{path}`), which forwards GitHub's own answer:
 * each a builder from overrides of a default value, which `fake-server.test.ts` holds to
 * `proxy-contract.json` and to what the dashboard reads of it.
 */

import { gitHubAnswerBuilder } from "../fake-server";

/** What the dashboard reads of a pull request or an issue (`features/issue/GitHubLink.tsx`,
 *  `features/refs/Unfurl.tsx`); GitHub's answer passes through whole, the rest included. */
interface GitHubReference {
  body?: string | null;
  head?: { sha: string };
  merged?: boolean;
  state: string;
  title: string;
}

/** `GET /api/github/rest/repos/acme/dispatch/pulls/8`: an open pull request. */
export const pullRequest = gitHubAnswerBuilder<GitHubReference>("repos/acme/dispatch/pulls/8", {
  body: null,
  head: { sha: "0123456789abcdef0123456789abcdef01234567" },
  merged: false,
  state: "open",
  title: "Ship the widgets",
});

/** `GET /api/github/rest/repos/acme/widgets/issues/7`: an open issue with no body, as the
 *  dashboard's GitHub card reads one (`features/refs/Unfurl.tsx`). */
export const gitHubIssue = gitHubAnswerBuilder<GitHubReference>("repos/acme/widgets/issues/7", {
  body: null,
  state: "open",
  title: "Widgets stop at seven",
});
