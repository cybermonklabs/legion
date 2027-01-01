/** @stack real the Artifacts disclosures use PostgreSQL's reference graph. */
import { createIssue, createProject } from "./api";
import { insertItems } from "./hand-written-rows";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

const OUTGOING = 60;
const INCOMING = 4_702;

// SLOW(>=2s): seeds a production-sized incoming list and measures through the quiet window.
test("Artifacts reads one summary of the references, which answers 304 unchanged, and pages of mentions on request", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "REF", name: "Reference paging" });
  const issue = await createIssue({
    project: "REF",
    title: "Reference target",
    spec: "# Reference target",
  });
  const other = await createIssue({ project: "REF", title: "Reference source" });
  const target = sqlLiteral(issue.key);
  const source = sqlLiteral(other.key);
  await insertItems(`
    with incoming as (
      insert into comments (issue_key, author, body)
      select ${source}, '{"kind":"user","id":"alice"}'::jsonb,
        '**Reference ' || n || '** to dispatch://' || ${target} || ' ' ||
        repeat('The reference label contains *formatted text* and a few words. ', 8)
      from generate_series(1, ${INCOMING}) n returning id
    ), outgoing as (
      insert into comments (issue_key, author, body)
      select ${target}, '{"kind":"user","id":"alice"}'::jsonb,
        string_agg('dispatch://' || ${source} || '/comment/' || picked.id, ' ')
      from (select id from incoming order by id limit ${OUTGOING}) picked returning id
    ), backlinks as (
      insert into refs (from_kind, from_id, to_kind, to_id)
      select 'comment', id::text, 'issue', ${target} from incoming
      on conflict do nothing
    )
    insert into refs (from_kind, from_id, to_kind, to_id)
    select 'comment', outgoing.id::text, 'comment', picked.id::text
    from outgoing cross join (select id from incoming order by id limit ${OUTGOING}) picked
    on conflict do nothing
  `);

  const traffic = watchApiRequests(page);
  const responses: Promise<{ path: string; status: number; bytes: number }>[] = [];
  let measuring = false;
  let socketBytes = 0;
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      if (measuring) socketBytes += Buffer.byteLength(payload);
    });
  });
  page.on("response", (response) => {
    const { pathname, search } = new URL(response.url());
    if (!measuring || (!pathname.startsWith("/api/") && !pathname.startsWith("/auth/"))) return;
    const path = pathname + search;
    const status = response.status();
    responses.push(
      status >= 300 && status < 400
        ? Promise.resolve({ path, status, bytes: 0 })
        : response.body().then((body) => ({ path, status, bytes: body.length }))
    );
  });

  await page.goto(`/issues/${issue.key}`);
  const tab = page.getByRole("tab", { name: "Artifacts" });
  await expectQueriesSettled(page, traffic, () => expect(tab).toBeVisible());
  const panel = page.getByRole("tabpanel", { name: "Artifacts" });
  const outgoing = panel.getByText(`References (${OUTGOING})`, { exact: true });
  const incoming = panel.getByText(`Referenced by (${INCOMING - OUTGOING})`, { exact: true });
  measuring = true;
  await tab.click();
  await expectQueriesSettled(page, traffic, async () => {
    await expect(outgoing).toBeVisible();
    await expect(incoming).toBeVisible();
  });
  measuring = false;
  const answers = await Promise.all(responses);
  const json = answers.reduce((total, answer) => total + answer.bytes, 0);
  const refs = answers.filter(({ path }) => /^\/api\/v\d+\/issues\/[^/]+\/reference/u.test(path));
  const singleComments = answers.filter(({ path }) =>
    /^\/api\/v1\/comments\/[^/?]+(?:\?|$)/u.test(path)
  );
  console.log(
    `page-reads view=Artifacts trigger=press total=${json + socketBytes} json=${json} socket=${socketBytes} reads=${answers.length} references=${JSON.stringify(refs)} single_comments=${singleComments.length}`
  );
  const summary = `/api/v2/issues/${issue.key}/reference-summary`;
  expect(refs.map(({ path }) => path)).toEqual([summary]);
  const first = await page.request.get(summary);
  const again = await page.request.get(summary, {
    headers: { "If-None-Match": first.headers().etag ?? "" },
  });
  expect(again.status()).toBe(304);
  expect(singleComments).toEqual([]);
  expect(json + socketBytes).toBeLessThanOrEqual(2_000_000);

  const referenceRows = panel
    .getByRole("region", { name: "References", exact: true })
    .getByRole("listitem");
  await outgoing.click();
  await expect(referenceRows).toHaveCount(50);
  await panel.getByRole("button", { name: "Show more references", exact: true }).click();
  await expect(referenceRows).toHaveCount(OUTGOING);
  await expect(
    panel.getByRole("button", { name: "Show more references", exact: true })
  ).toHaveCount(0);
  await incoming.click();
  const incomingRows = panel
    .getByRole("region", { name: "Referenced by", exact: true })
    .getByRole("listitem");
  await expect(incomingRows).toHaveCount(50);
  await panel.getByRole("button", { name: "Show more references", exact: true }).click();
  await expect(incomingRows).toHaveCount(100);
});
