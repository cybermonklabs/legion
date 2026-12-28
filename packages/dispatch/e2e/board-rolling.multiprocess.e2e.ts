/** @stack real two Dispatch builds behind one origin; the previous release's QUERY_KEY_UNKNOWN
 *  answer and the response attribution header are the assertion */
import { createIssue, createProject } from "./api";
import { pinnedTo, responseAttributionHeader } from "./harness-processes";
import { expect, test } from "./test";

const project = "ROLL";

test("a filtered Board draws after its first read reaches the previous release", async ({
  page,
}) => {
  test.skip(!process.env.DISPATCH_E2E_BINARY_B, "requires the previous release as process B");
  await createProject({ key: project, name: "Board rolling release" });
  const sought = await createIssue({ project, title: "Wanted card" });
  const other = await createIssue({ project, title: "Other card" });
  await page.addInitScript(() => {
    localStorage.setItem("dispatch.project.issue-view:alice", "board");
  });
  let attempts = 0;
  const acceptedRead = (url: URL) =>
    url.pathname === `/api/v2/projects/${project}/issues` &&
    url.searchParams.get("status") === "triage" &&
    url.searchParams.get("q") === "Wanted";
  await page.route("**/*", (route) => {
    const targeted = acceptedRead(new URL(route.request().url()));
    const process = targeted && attempts++ === 0 ? "b" : "a";
    return route.continue({ headers: { ...route.request().headers(), ...pinnedTo(process) } });
  });
  const refused = page.waitForResponse(
    (response) => acceptedRead(new URL(response.url())) && response.status() === 400
  );
  const answered = page.waitForResponse(
    (response) => acceptedRead(new URL(response.url())) && response.status() === 200
  );
  await page.goto(`/projects/${project}/issues?q=Wanted`);
  const old = await refused;
  expect(await old.json()).toMatchObject({ code: "QUERY_KEY_UNKNOWN", key: "q" });
  expect(JSON.parse(old.headers()[responseAttributionHeader.toLowerCase()] ?? "{}")).toMatchObject({
    process: "b",
  });
  const current = await answered;
  expect(
    JSON.parse(current.headers()[responseAttributionHeader.toLowerCase()] ?? "{}")
  ).toMatchObject({ process: "a" });
  const board = page.getByRole("region", { name: "Project board", exact: true });
  await expect(board.getByRole("article", { name: `${sought.key} Wanted card` })).toBeVisible();
  await expect(board.getByRole("article", { name: `${other.key} Other card` })).toHaveCount(0);
  await expect(board.getByRole("alert")).toHaveCount(0);
  expect(attempts).toBe(2);
});
