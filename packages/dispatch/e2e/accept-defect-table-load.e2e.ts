/** The priorities table's first load: the read of the priorities carries each description's
 *  references with their titles (`description_references`), so a closed row's excerpt, which draws
 *  its description's start on one line with each reference as its title (`PlainText` in
 *  `priorities-columns.tsx`), needs no read of a record its description cites.
 *
 *  @stack real the titles are what the server's read of the priorities answers, and the reads the
 *  page makes are counted as it sends them */
import {
  createAsk,
  createComment,
  createIssue,
  createPriority,
  createProject,
} from "./api";
import { expect, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";

/** A read of one record a description can cite: the batched reads, and each record's own. */
const CITED_READ =
  /^\/api\/v[12]\/(reference-targets|reference-reads|references)\b|^\/api\/v1\/issues\/[^/]+\/summary$|^\/api\/v1\/(asks|comments|artifacts)\//;

test("the priorities table's closed rows read none of the records their descriptions cite", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const named = await createIssue({ project: "CORE", title: "Curl and TLS" });
  const ask = await createAsk(cited.key, { question: "Which item builds the method?" });
  const comment = await createComment(cited.key, { body: "The order moved below sales." });
  await createPriority({
    description: `The method is the item (dispatch://${cited.key}/ask/${ask.id}); it follows ${named.key} (dispatch://${cited.key}/comment/${comment.id}), and the order is dispatch://${cited.key}.`,
    owner: "alice",
    title: "Cites four",
  });
  const traffic = watchApiRequests(page);
  await page.goto("/priorities");
  // The scope: the row is drawn, closed, with its excerpt.
  const priorities = page.getByRole("region", { name: "Priorities" });
  await expect(priorities.getByRole("button", { name: "Open #1 Cites four" })).toBeVisible();
  await expect(priorities.getByText(/The method is the item/)).toBeVisible();
  await expectLoadSettled(traffic);
  expect(
    traffic.requests.filter((request) => CITED_READ.test(request.path)),
    "the page's reads of the records its descriptions cite"
  ).toEqual([]);
});
