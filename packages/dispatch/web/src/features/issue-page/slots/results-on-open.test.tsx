import { expect, spyOn, test } from "bun:test";
import type { CheckBlock, IssueCheckResults } from "@legion/contracts";
import { act, type RenderResult, waitFor } from "@testing-library/react";
import { http } from "msw";

import { appQueryClient, inABrowser } from "../../../__tests__/app-query-client";
import { onFakeClock, onRealTurns, tick } from "../../../__tests__/fake-clock";
import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import { legionIssueQuery } from "../../../api/legion-issue";
import { issueResultsQuery, standingResultsQuery } from "../../../api/queries";
import { type DispatchQueryClient, readOut } from "../../../api/query-client";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { KEY } from "../../decision-card/decision-fixture";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import type { Preset } from "../page-words";
import {
  COMMIT,
  check,
  result,
  VERIFICATION_SLUG,
} from "../verification-filter/verification-fixtures";
import { drawStage, stubReads } from "./stage-fixtures";

const CHECK_ID = "c-ci";
const CHECK_WORDS = "The browser opens the issue.";
const RUN = "browser-tests";
const REPO = "acme/widgets";
const DOCUMENT = {
  ...artifact("artifact-verification", VERIFICATION_SLUG),
  role: "verification",
} as const;
const BASIS = { commit: COMMIT, kind: "pull_request", pull_request: 7 } as const;
const PASS = result({
  actor: { id: "github-actions", kind: "github_app" },
  check_block_id: CHECK_ID,
  commit_stands: { answer: "at_basis", basis: BASIS },
  id: "ci-run:9001",
  observed: "conclusion: success\n41 passed",
  role: "ci",
  run: RUN,
  session: "",
});
const CHECK = check({
  block_id: CHECK_ID,
  ci_check: RUN,
  compared_with: [BASIS],
  repo: REPO,
  run: "",
  text: CHECK_WORDS,
});
const PASSED_CI = {
  case: "success",
  commit: COMMIT,
  detail: `CI run ${RUN} concluded success at ${COMMIT}, the head of ${REPO}#7.`,
  line: `- Check ${CHECK_ID} (before_merge): CI run ${RUN} passed at ${COMMIT}`,
  repo: REPO,
  result: PASS.id,
  run: RUN,
  state: "pass",
} satisfies NonNullable<CheckBlock["ci"]>;
const UNREAD_CI = {
  case: "read_failed",
  commit: COMMIT,
  detail: `Dispatch could not read CI run ${RUN} at ${COMMIT}, the head of ${REPO}#7.`,
  line: `- Check ${CHECK_ID} (before_merge): CI run ${RUN} has no result (read_failed)`,
  repo: REPO,
  run: RUN,
  state: "unread",
} satisfies NonNullable<CheckBlock["ci"]>;

function results(block: CheckBlock): IssueCheckResults {
  return { checks: [block], issue: KEY, verification_artifact_id: DOCUMENT.id };
}

const passed = results({
  ...CHECK,
  ci: PASSED_CI,
  pass_stands: {
    answer: "yes",
    roles: ["ci"],
    subjects: [{ answer: "yes", basis: BASIS, ci: PASSED_CI, results: [PASS.id], roles: ["ci"] }],
  },
  results: [PASS],
});
const unread = results({
  ...CHECK,
  ci: UNREAD_CI,
  ci_unread: true,
  pass_stands: {
    answer: "unknown",
    subjects: [{ answer: "unknown", basis: BASIS, ci: UNREAD_CI, reason: "read_failed" }],
  },
  results: [],
});

const BASE_ISSUE = issueDetails();
const ISSUE = {
  ...BASE_ISSUE,
  artifacts: [...(BASE_ISSUE.artifacts ?? []), DOCUMENT],
  verification_artifact_id: DOCUMENT.id,
};

function stubIssueReads() {
  return [
    ...stubReads({ results: false }),
    spyOn(api, "getIssue").mockResolvedValue(ISSUE),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
  ];
}

function drawView(client: DispatchQueryClient, preset: Preset): RenderResult {
  client.setQueryData(legionIssueQuery(KEY).queryKey, {
    ...configuredFalse,
    issue: KEY,
    project: ISSUE.project,
  });
  return drawStage("", { client, issue: ISSUE, preset });
}

const VIEWS = [
  {
    name: "Dashboard",
    passedState: "1/1",
    preset: "dashboard",
    resultKey: standingResultsQuery(KEY, false).queryKey,
    unreadState: "0/1",
  },
  {
    name: "Verification",
    passedState: PASS.id,
    preset: "verification",
    resultKey: issueResultsQuery(KEY).queryKey,
    unreadState: null,
  },
] as const;

async function statusOf(view: RenderResult, preset: (typeof VIEWS)[number]["preset"]) {
  if (preset === "dashboard") {
    const meter = await view.findByRole("meter", { name: "Checks passed" });
    return () => `${meter.getAttribute("aria-valuenow")}/${meter.getAttribute("aria-valuemax")}`;
  }
  await view.findByText(CHECK_WORDS);
  return () =>
    view.container
      .querySelector("[data-verification-check] [data-verification-result][data-result-stands]")
      ?.getAttribute("data-node-id") ?? null;
}

test.each([...VIEWS])(
  "$name rereads issue results on every opening without a check event",
  async ({ passedState, preset, resultKey, unreadState }) => {
    let answer = unread;
    let requests = 0;
    answerRequests(
      http.get(`/api/v1/issues/${KEY}/results`, () => {
        requests++;
        return Response.json(answer);
      }),
      http.get(`/api/v2/issues/${KEY}/checks`, () => {
        requests++;
        const { checks: items, ...document } = answer;
        return Response.json({ ...document, items, limit: 200, offset: 0, total: 1 });
      })
    );
    const stubs = stubIssueReads();
    const cold = appQueryClient();
    const client = appQueryClient();

    async function open(cache: DispatchQueryClient) {
      const before = requests;
      const view = drawView(cache, preset);
      try {
        const status = await statusOf(view, preset);
        await act(async () => {
          await readOut(cache, resultKey);
        });
        await waitFor(() => expect(cache.getQueryState(resultKey)?.status).toBe("success"));
        return { reads: requests - before, status: status() };
      } finally {
        view.unmount();
      }
    }

    try {
      expect(await open(cold), "a first read of the unread response").toEqual({
        reads: 1,
        status: unreadState,
      });
      answer = passed;
      expect(await open(client), "a first read of the passing response").toEqual({
        reads: 1,
        status: passedState,
      });

      answer = unread;
      const duringOutage = await open(client);
      answer = passed;
      const afterRecovery = await open(client);

      expect({ duringOutage, afterRecovery }).toEqual({
        duringOutage: { reads: 1, status: unreadState },
        afterRecovery: { reads: 1, status: passedState },
      });
    } finally {
      client.clear();
      cold.clear();
      for (const stub of stubs) stub.mockRestore();
    }
  }
);

interface OpenPage {
  answer: IssueCheckResults;
  reads: number;
}

function leftOpen(
  preset: Preset,
  answer: IssueCheckResults,
  body: (page: OpenPage, view: RenderResult) => Promise<void>
): Promise<void> {
  return inABrowser(() =>
    onFakeClock(async () => {
      const page: OpenPage = { answer, reads: 0 };
      const read = async () => {
        page.reads += 1;
        return page.answer;
      };
      const stubs = [
        ...stubIssueReads(),
        spyOn(api, "getIssueChecks").mockImplementation(read),
        spyOn(api, "getIssueResults").mockImplementation(read),
      ];
      const client = appQueryClient();
      const view = drawView(client, preset);
      try {
        await onRealTurns(
          () => page.reads > 0 && client.isFetching() === 0,
          `the ${preset} view's first reads`
        );
        await body(page, view);
      } finally {
        view.unmount();
        client.clear();
        for (const stub of stubs) stub.mockRestore();
      }
    })
  );
}

test.each([...VIEWS])(
  "$name left open while CI could not be read shows the recovery without an event",
  ({ passedState, preset, unreadState }) =>
    leftOpen(preset, unread, async (page, view) => {
      const drawn = () =>
        preset === "dashboard"
          ? view.queryByRole("meter", { name: "Checks passed" })
          : view.queryByText(CHECK_WORDS);
      await onRealTurns(() => drawn() !== null, `the ${preset} view's check`);
      const status = await statusOf(view, preset);
      expect(status()).toBe(unreadState);

      page.answer = passed;
      await tick(28_000);
      expect(status()).toBe(unreadState);
      await tick(3_000);
      expect(status()).toBe(passedState);
    })
);

test.each(["verification", "plan", "spec"] as const)(
  "the %s view sends one read for each wait while CI could not be read, and none after",
  (preset) =>
    leftOpen(preset, unread, async (page) => {
      const reads = [page.reads];
      for (const seconds of [31, 60, 120]) {
        await tick(seconds * 1_000);
        reads.push(page.reads);
      }
      expect(reads).toEqual([1, 2, 3, 4]);

      page.answer = passed;
      await tick(30 * 60_000);
      expect(page.reads).toBe(5);
    })
);
