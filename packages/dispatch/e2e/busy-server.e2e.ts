/** @stack real a server whose own limit holds two open documents, and three pages of three people */
import { createIssue, createProject, getArtifactText, listOpenRooms, quiesceDocuments } from "./api";
import { connectedDot, documentEditor, documentTransport, openSpec, typeAtEnd } from "./editor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const BUSY =
  "Dispatch is busy right now. This page will connect on its own, so you don't need to reload it.";

const busy = (page: Page) => page.getByRole("status").filter({ hasText: BUSY });
const row = (words: string) => console.log(`ROW ${words}`);
// The server's own figure: what its open documents are charged against the limit.
async function charged(page: Page): Promise<string> {
  const text = await (await page.request.get("/metrics")).text();
  const lines = text.split("\n").filter((line) => /^envoy_dispatch_room_(charged|limit)[a-z_]*[ {]/u.test(line));
  return lines.join("; ") || "no figure";
}
const count = (text: string, words: string) => text.split(words).length - 1;

test("with a limit of two documents a third page says Dispatch is busy and opens by itself when one leaves", async ({
  browser,
}) => {
  test.setTimeout(400_000);
  await createProject({ key: "LIMIT", name: "Two documents" });
  const issues = [];
  for (const name of ["first", "second", "third"]) {
    issues.push(
      await createIssue({ project: "LIMIT", spec: `The words of the ${name}.\n`, title: name })
    );
  }
  const [first, second, third] = issues;
  if (!first || !second || !third) throw new Error("three documents");
  await expect
    .poll(async () => {
      await quiesceDocuments();
      return (await listOpenRooms()).rooms;
    })
    .toEqual([]);

  const people = await Promise.all(["alice", "bob", "carol"].map((login) => asUser(browser, login)));
  try {
    const [one, two, three] = await Promise.all(people.map((person) => person.newPage()));
    if (!one || !two || !three) throw new Error("three pages");
    const transports = [await documentTransport(one), await documentTransport(two)] as const;
    await openSpec(one, first.key, "The words of the first.");
    await openSpec(two, second.key, "The words of the second.");
    const both = [first.primary_artifact_id, second.primary_artifact_id].sort();
    await expect.poll(async () => [...(await listOpenRooms()).rooms].sort()).toEqual(both);
    row("two pages use two documents, and both are connected");
    row(`charge before typing: ${await charged(one)}`);

    await typeAtEnd(one, "FIRSTBEFORE");
    await typeAtEnd(two, "SECONDBEFORE");
    await three.goto(`/issues/${third.key}/spec`);
    await expect(busy(three)).toBeVisible({ timeout: 45_000 });
    await three.evaluate(() => Object.assign(window, { __sameLoad: true }));
    row(`the third page says: ${BUSY}`);

    const until = Date.now() + 30_000;
    let typed = 0;
    while (Date.now() < until) {
      typed += 1;
      await one.keyboard.type(` f${typed}x`);
      await two.keyboard.type(` s${typed}x`);
      await expect(busy(three), `the third page after ${typed} typed words`).toBeVisible();
      expect([...(await listOpenRooms()).rooms].sort()).toEqual(both);
      if (typed % 10 === 0) row(`charge after ${typed} words in each: ${await charged(one)}`);
      await two.waitForTimeout(500);
    }
    for (const [index, transport] of transports.entries()) {
      expect(transport.closes(), `closes of page ${index + 1}`).toEqual([]);
    }
    await expect(connectedDot(one)).toHaveText("connected");
    await expect(connectedDot(two)).toHaveText("connected");
    row(`for 30 s the third page stays busy, and no document that is typed in closes (${typed} words each)`);

    await two.keyboard.type(" SECONDLAST");
    await two.close();
    const left = Date.now();
    const name = new Map(issues.map((issue) => [issue.primary_artifact_id, issue.title]));
    for (let look = 0; look < 150 && (await busy(three).count()) > 0; look += 1) {
      const open = (await listOpenRooms()).rooms.map((id) => name.get(id) ?? "another");
      if (look < 10 || look % 5 === 0) {
        row(`${Date.now() - left} ms after the second page left, open: ${open.sort().join(", ")} | ${await charged(one)}`);
      }
      await three.waitForTimeout(1000);
    }
    await expect(busy(three)).toHaveCount(0);
    await expect(documentEditor(three)).toContainText("The words of the third.", { timeout: 60_000 });
    await expect(connectedDot(three)).toHaveText("connected", { timeout: 60_000 });
    expect(await three.evaluate(() => "__sameLoad" in window), "the third page was not reloaded").toBe(true);
    row(`the third page opens by itself ${Date.now() - left} ms after the second leaves, in the same load | ${await charged(one)}`);
    await typeAtEnd(three, "THIRDTYPED");
    await one.keyboard.type(" FIRSTLAST");

    for (const [id, words] of [
      [first.primary_artifact_id, ["FIRSTBEFORE", "FIRSTLAST", ...Array.from({ length: typed }, (_, n) => ` f${n + 1}x`)]],
      [second.primary_artifact_id, ["SECONDBEFORE", "SECONDLAST", ...Array.from({ length: typed }, (_, n) => ` s${n + 1}x`)]],
      [third.primary_artifact_id, ["THIRDTYPED"]],
    ] as const) {
      await expect
        .poll(async () => {
          const { markdown } = await getArtifactText(id);
          return words.filter((word) => count(markdown, word) !== 1);
        }, { message: "each typed word that the store does not hold once", timeout: 20_000 })
        .toEqual([]);
    }
    expect(transports[0].closes(), "closes of the first page at the end").toEqual([]);
    row("the store holds each typed word of the three documents once");
  } finally {
    await Promise.all(people.map((person) => person.close()));
  }
});
