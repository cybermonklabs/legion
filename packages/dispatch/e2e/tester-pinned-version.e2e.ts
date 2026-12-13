/** @stack real the server deletes one version of an issue image and then the whole image, and
 *  answers each reference read of a picture pinned to a version with the version's mark. Tester's
 *  own throwaway drive of INFRA-4892's pinned picture; never committed. */
import { deflateSync } from "node:zlib";

import { expect, type Locator, type Page, test } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject, uploadIssueFile } from "./api";
import { documentEditor } from "./editor";
import { header, openConfirmation } from "./file-delete-helpers";
import { resetDatabase } from "./seed";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

function crc32(bytes: Buffer): number {
  let c = ~0;
  for (const byte of bytes) {
    c ^= byte;
    for (let k = 0; k < 8; k++) c = c & 1 ? (c >>> 1) ^ 0xedb88320 : c >>> 1;
  }
  return ~c >>> 0;
}

function chunk(type: string, data: Buffer): Buffer {
  const length = Buffer.alloc(4);
  length.writeUInt32BE(data.length);
  const body = Buffer.concat([Buffer.from(type, "ascii"), data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body));
  return Buffer.concat([length, body, crc]);
}

/** A 1x1 RGBA PNG of one colour, so two versions hold different bytes and hashes. */
function png(r: number, g: number, b: number): Uint8Array<ArrayBuffer> {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(1, 0);
  ihdr.writeUInt32BE(1, 4);
  ihdr[8] = 8;
  ihdr[9] = 6;
  return new Uint8Array(
    Buffer.concat([
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
      chunk("IHDR", ihdr),
      chunk("IDAT", deflateSync(Buffer.from([0, r, g, b, 255]))),
      chunk("IEND", Buffer.alloc(0)),
    ])
  );
}

function deletedMark(scope: Locator): Locator {
  return scope.locator("[data-post-deleted]").filter({ hasText: /^Deleted by alice/u });
}

async function drawn(picture: Locator): Promise<void> {
  const img = picture.locator("img");
  await picture.scrollIntoViewIfNeeded();
  await expect
    .poll(() => img.evaluate((element: HTMLImageElement) => element.naturalWidth))
    .toBeGreaterThan(0);
}

/** Every GET under /api/ the page sends, in order, as path?query. */
function recordGets(page: Page): string[] {
  const gets: string[] = [];
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const url = new URL(request.url());
    if (url.pathname.startsWith("/api/")) gets.push(`${url.pathname}${url.search}`);
  });
  return gets;
}

async function seed() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const first = await uploadIssueFile(issue.key, {
    bytes: png(255, 0, 0),
    contentType: "image/png",
    name: "shot.png",
  });
  const second = await uploadIssueFile(issue.key, {
    bytes: png(0, 0, 255),
    contentType: "image/png",
    name: "shot.png",
  });
  expect(second.artifact.id).toBe(first.artifact.id);
  const { id, name, slug } = first.artifact;
  const address = `dispatch://${issue.key}/artifact/${slug}`;
  const gallery = await createIssueArtifact(issue.key, {
    content: `# Gallery\n\n![v1](${address}@v1)\n\n![v2](${address}@v2)\n\n![latest](${address})\n\nBelow the pictures.\n`,
    name: "Gallery",
  });
  return {
    address,
    filePath: `/issues/${issue.key}/artifacts/${slug}`,
    galleryPath: `/issues/${issue.key}/artifacts/${gallery.artifact.slug}`,
    id,
    issue,
    name,
    slug,
  };
}

function pictures(page: Page, address: string) {
  const editor = documentEditor(page);
  return {
    latest: editor.locator(`[data-dispatch-doc-picture="${address}"]`),
    v1: editor.locator(`[data-dispatch-doc-picture="${address}@v1"]`),
    v2: editor.locator(`[data-dispatch-doc-picture="${address}@v2"]`),
  };
}

function namesReadIndex(gets: string[], ref: string): number {
  return gets.findIndex(
    (get) =>
      get.startsWith("/api/v1/reference-targets") &&
      new URLSearchParams(get.split("?")[1] ?? "").getAll("ref").includes(ref)
  );
}

function bytesReads(gets: string[], slug: string, id: string, version: number): string[] {
  return gets.filter(
    (get) =>
      !get.startsWith("/api/v1/reference-targets") &&
      (get.includes(`/artifacts/${slug}/versions/${version}`) ||
        get.includes(`/artifacts/${id}/versions/${version}`))
  );
}

test("an issue document's picture pinned to a deleted version draws Deleted with no byte read, its other versions still draw, and each pinned picture reads its names before its bytes", async ({
  page,
}) => {
  const data = await seed();
  const first = recordGets(page);
  await page.goto(data.galleryPath);
  await expect(documentEditor(page)).toContainText("Below the pictures.");
  let shown = pictures(page, data.address);
  for (const picture of [shown.v1, shown.v2, shown.latest]) await drawn(picture);
  for (const version of [1, 2]) {
    const named = namesReadIndex(first, `${data.address}@v${version}`);
    const bytes = first.indexOf(bytesReads(first, data.slug, data.id, version)[0] ?? "");
    expect(named, `no names read of @v${version}: ${first.join("\n")}`).not.toBe(-1);
    expect(bytes, `no bytes read of v${version}: ${first.join("\n")}`).not.toBe(-1);
    expect(named, `@v${version}'s bytes were read before its names`).toBeLessThan(bytes);
  }

  await page.goto(`${data.filePath}?v=1`);
  await expect(header(page).getByRole("heading", { name: data.name })).toBeVisible();
  const dialog = await openConfirmation(
    page,
    "Delete version 1",
    `Delete version 1 of ${data.name}?`
  );
  await expect(
    dialog.getByRole("list", { name: "Linked items" }).locator('a[href*="gallery"]')
  ).toHaveCount(1);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page.getByTestId("deleted-version")).toBeVisible();
  const gone = await page.request.get(`/api/v1/artifacts/${data.id}/versions/1`);
  expect(gone.status()).toBe(410);
  expect(await gone.text()).toContain('"ARTIFACT_DELETED"');

  const second = recordGets(page);
  await page.goto(data.galleryPath);
  await expect(documentEditor(page)).toContainText("Below the pictures.");
  shown = pictures(page, data.address);
  await shown.v1.scrollIntoViewIfNeeded();
  await expect(deletedMark(shown.v1)).toHaveCount(1);
  await expect(shown.v1.locator("img")).toHaveCount(0);
  await drawn(shown.v2);
  await drawn(shown.latest);
  await expect(deletedMark(shown.v2)).toHaveCount(0);
  await expect(deletedMark(shown.latest)).toHaveCount(0);
  expect(bytesReads(second, data.slug, data.id, 1), "the page read the deleted version's bytes").toEqual(
    []
  );

  await page.goto(data.filePath);
  await expect(header(page).getByRole("heading", { name: data.name })).toBeVisible();
  const whole = await openConfirmation(page, "Delete", `Delete ${data.name}?`);
  await whole.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${data.issue.key}`, "u"));
  const third = recordGets(page);
  await page.goto(data.galleryPath);
  await expect(documentEditor(page)).toContainText("Below the pictures.");
  shown = pictures(page, data.address);
  for (const picture of [shown.v1, shown.v2, shown.latest]) {
    await picture.scrollIntoViewIfNeeded();
    await expect(deletedMark(picture)).toHaveCount(1);
    await expect(picture.locator("img")).toHaveCount(0);
  }
  expect(
    [1, 2].flatMap((version) => bytesReads(third, data.slug, data.id, version)),
    "the page read the deleted file's bytes"
  ).toEqual([]);
});

test("a document left open while a version it pins is deleted elsewhere draws Deleted there without a reload", async ({
  page,
  context,
}) => {
  const data = await seed();
  await page.goto(data.galleryPath);
  await expect(documentEditor(page)).toContainText("Below the pictures.");
  const shown = pictures(page, data.address);
  for (const picture of [shown.v1, shown.v2, shown.latest]) await drawn(picture);

  const other = await context.newPage();
  await other.goto(`${data.filePath}?v=1`);
  await expect(header(other).getByRole("heading", { name: data.name })).toBeVisible();
  const dialog = await openConfirmation(
    other,
    "Delete version 1",
    `Delete version 1 of ${data.name}?`
  );
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(other.getByTestId("deleted-version")).toBeVisible();
  await other.close();

  await shown.v1.scrollIntoViewIfNeeded();
  await expect(deletedMark(shown.v1)).toHaveCount(1, { timeout: 15_000 });
  await expect(shown.v1.locator("img")).toHaveCount(0);
  await drawn(shown.v2);
  await expect(deletedMark(shown.v2)).toHaveCount(0);
});

test("an image embedded in a comment, drawn before the delete, draws Deleted after it with no byte read", async ({
  page,
}) => {
  const { createComment } = await import("./api");
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const uploaded = await uploadIssueFile(issue.key, {
    bytes: png(0, 255, 0),
    contentType: "image/png",
    name: "green.png",
  });
  const { id, name, slug } = uploaded.artifact;
  const address = `dispatch://${issue.key}/artifact/${slug}`;
  const comment = await createComment(issue.key, {
    body: `Latest:\n\n![green](${address})\n\nPinned:\n\n![green v1](${address}@v1)\n`,
  });
  const turn = page.locator(`[data-turn="comment:${comment.id}"]`);
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(turn).toBeVisible();
  const imgs = turn.locator("img");
  await expect(imgs).toHaveCount(2);
  for (const img of await imgs.all()) {
    await img.scrollIntoViewIfNeeded();
    await expect
      .poll(() => img.evaluate((element: HTMLImageElement) => element.naturalWidth))
      .toBeGreaterThan(0);
  }

  await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
  await expect(header(page).getByRole("heading", { name })).toBeVisible();
  const dialog = await openConfirmation(page, "Delete", `Delete ${name}?`);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}`, "u"));

  const gets = recordGets(page);
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(turn).toBeVisible();
  await turn.scrollIntoViewIfNeeded();
  await expect(deletedMark(turn)).toHaveCount(2);
  await expect(turn.locator("img")).toHaveCount(0);
  expect(bytesReads(gets, slug, id, 1), "the page read the deleted image's bytes").toEqual([]);
});

test("a message and a document that link to one deleted version show Deleted, while the file stays live", async ({
  page,
}) => {
  const { createMessage } = await import("./api");
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const first = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from("%PDF-1.4\n% first\n")),
    contentType: "application/pdf",
    name: "report.pdf",
  });
  await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(Buffer.from("%PDF-1.4\n% second\n")),
    contentType: "application/pdf",
    name: "report.pdf",
  });
  const { name, slug } = first.artifact;
  const pinned = `dispatch://${issue.key}/artifact/${slug}@v1`;
  const message = await createMessage(
    issue.key,
    { body: `Read ${pinned} before the review.` },
    { actor: { id: "e2e-file-delete", kind: "session" }, as: "agent" }
  );
  const note = await createIssueArtifact(issue.key, {
    content: `# Reading list\n\nThe draft is ${pinned}.\n`,
    name: "Reading list",
  });
  await page.goto(`/issues/${issue.key}/artifacts/${slug}?v=1`);
  const dialog = await openConfirmation(page, "Delete version 1", `Delete version 1 of ${name}?`);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page.getByTestId("deleted-version")).toBeVisible();

  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(deletedMark(page.locator(`[data-turn="message:${message.id}"]`))).toHaveCount(1);
  await page.goto(`/issues/${issue.key}/artifacts/${note.artifact.slug}`);
  await expect(
    documentEditor(page).locator(`a.dispatch-reference[data-dispatch-href="${pinned}"]`)
  ).toHaveText("Deleted by alice");
  await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
  await expect(header(page).getByRole("heading", { name })).toBeVisible();
  await expect(page.getByTestId("deleted-document")).toHaveCount(0);
});
