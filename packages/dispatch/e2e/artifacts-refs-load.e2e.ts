/** @stack real the Artifacts disclosures use PostgreSQL's reference graph. */
import { createIssue, createProject } from "./api";
import { insertItems } from "./hand-written-rows";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

const OUTGOING = 60;
const INCOMING = 4_702;

// SLOW(>=2s): seeds a production-sized incoming list and measures through the quiet window.
test("Artifacts reads reference counts before opening either disclosure", async ({ page }) => {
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
      insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
      select 'comment', id, '', 'mentions', 'issue', ${target}, now() from incoming
      on conflict do nothing
    )
    insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
    select 'comment', outgoing.id, '', 'mentions', 'comment', picked.id::text, now()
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
  const refs = answers.filter(({ path }) =>
    path.startsWith(`/api/v1/issues/${issue.key}/references?`)
  );
  const singleComments = answers.filter(({ path }) =>
    /^\/api\/v1\/comments\/[^/?]+(?:\?|$)/u.test(path)
  );
  console.log(
    `page-reads view=Artifacts trigger=press total=${json + socketBytes} json=${json} socket=${socketBytes} reads=${answers.length} references=${JSON.stringify(refs)} single_comments=${singleComments.length}`
  );
  expect(refs.map(({ path }) => new URLSearchParams(path.split("?")[1]).get("counts"))).toEqual([
    "only",
  ]);
  expect(singleComments).toEqual([]);
  expect(json + socketBytes).toBeLessThanOrEqual(2_000_000);

  const referenceRows = panel
    .getByRole("region", { name: "References", exact: true })
    .getByRole("listitem");
  await outgoing.click();
  await expect(referenceRows).toHaveCount(50);
  await panel.getByRole("button", { name: "Show more references", exact: true }).click();
  await expect(referenceRows).toHaveCount(OUTGOING);
  await incoming.click();
  await expect(
    panel.getByRole("region", { name: "Referenced by", exact: true }).getByRole("listitem")
  ).toHaveCount(50);
});
