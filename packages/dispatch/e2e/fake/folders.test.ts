import { afterEach, expect, test } from "bun:test";
import type { FolderV2 } from "@legion/contracts/dispatch-api-v2";
import { changeIssueState } from "./issue-state";
import { FOLDERS_ISSUE, foldersScenario } from "./scenarios/folders";
import { type Fake, startFake } from "./server";
import type { World } from "./world";

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function folders(): { running: Fake; world: World } {
  const scenario = foldersScenario();
  const running = startFake({
    endpoints: scenario.endpoints,
    log: () => {},
    world: scenario.world,
  });
  started.push(running);
  return { running, world: scenario.world };
}

let keys = 0;

async function call(running: Fake, method: string, path: string, body?: unknown, login?: string) {
  const headers: Record<string, string> = { origin: running.url };
  if (login !== undefined) headers.cookie = `dispatch_fake_login=${login}`;
  if (method !== "GET") {
    keys += 1;
    headers["idempotency-key"] = `folders-${keys}`;
  }
  if (body !== undefined) headers["content-type"] = "application/json";
  const response = await fetch(`${running.url}${path}`, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers,
    method,
  });
  const text = await response.text();
  return { body: text === "" ? undefined : JSON.parse(text), status: response.status };
}

function isFolder(value: unknown): value is FolderV2 {
  return (
    typeof value === "object" &&
    value !== null &&
    "id" in value &&
    typeof value.id === "string" &&
    "documents" in value &&
    Array.isArray(value.documents)
  );
}

function folderIn(body: unknown): FolderV2 {
  if (!isFolder(body)) throw new Error(`not a folder: ${JSON.stringify(body)}`);
  return body;
}

async function list(running: Fake, login?: string): Promise<readonly FolderV2[]> {
  const read = await call(
    running,
    "GET",
    "/api/v2/folders?issue=CORE-20&limit=200&offset=0",
    undefined,
    login
  );
  expect(read.status).toBe(200);
  const items =
    typeof read.body === "object" && read.body !== null && "items" in read.body
      ? read.body.items
      : [];
  return Array.isArray(items) ? items.filter(isFolder) : [];
}

function kindsIn(body: unknown): string[] {
  if (!Array.isArray(body)) return [];
  return body.map((row: unknown) =>
    typeof row === "object" && row !== null && "kind" in row ? String(row.kind) : ""
  );
}

async function clean(running: Fake): Promise<void> {
  const report = (await (await fetch(`${running.url}/__fake/report`)).json()) as Record<
    string,
    unknown
  >;
  expect(report.unanswered).toEqual([]);
  expect(report.offContract).toEqual([]);
  expect(report.hidden).toEqual([]);
}

const [RESEARCH, INTERVIEWS, DECEMBER, DESIGNS, SCREENS, ARCHIVE] = (
  FOLDERS_ISSUE.folders ?? []
).map(({ id }) => id);
const [ALICE_NOTES, , , , , , METRICS, , , , LONG] = (FOLDERS_ISSUE.filed ?? []).map(
  ({ id }) => id
);

test("the folders issue lists its documents and its folders, and a second reader reads what the first wrote", async () => {
  const { running } = folders();
  const artifacts = await call(running, "GET", "/api/v1/issues/CORE-20/artifacts?versions=latest");
  expect(artifacts.status).toBe(200);
  expect(kindsIn(artifacts.body).sort()).toEqual([
    ...Array.from({ length: 8 }, () => "doc"),
    "file",
    "file",
    "image",
    "image",
  ]);
  expect((await list(running)).map(({ name }) => name)).toEqual([
    "Research",
    "Interviews",
    "December 2026",
    "Designs",
    "Screens",
    "Archive",
  ]);
  const made = await call(running, "POST", "/api/v2/folders", {
    issue: "CORE-20",
    name: "  Plans  ",
  });
  expect(made).toMatchObject({ body: { name: "Plans" }, status: 201 });
  expect((await list(running, "bob")).some(({ name }) => name === "Plans")).toBe(true);
  await clean(running);
});

test("a folder moves, renames and files documents, and refuses a cycle, a depth past 8 and a bad name", async () => {
  const { running } = folders();
  expect(
    (await call(running, "PATCH", `/api/v2/folders/${RESEARCH}`, { parent_id: DECEMBER })).body
  ).toMatchObject({
    code: "FOLDER_CYCLE",
  });
  expect(
    (await call(running, "PATCH", `/api/v2/folders/${ARCHIVE}`, { name: " " })).body
  ).toMatchObject({
    code: "INVALID_FOLDER",
  });
  expect(
    (await call(running, "PATCH", `/api/v2/folders/${ARCHIVE}`, { name: "x".repeat(201) })).status
  ).toBe(400);
  let parent: string | undefined = DECEMBER;
  for (let depth = 4; depth <= 8; depth += 1) {
    const made = await call(running, "POST", "/api/v2/folders", {
      issue: "CORE-20",
      name: `Level ${depth}`,
      parent_id: parent,
    });
    expect(made.status).toBe(201);
    parent = folderIn(made.body).id;
  }
  const deep = await call(running, "POST", "/api/v2/folders", {
    issue: "CORE-20",
    name: "Level 9",
    parent_id: parent,
  });
  expect(deep).toMatchObject({ body: { code: "FOLDER_TOO_DEEP" }, status: 409 });
  expect(
    (await call(running, "PATCH", `/api/v2/folders/${SCREENS}`, { parent_id: parent })).status
  ).toBe(409);

  const moved = await call(running, "PATCH", `/api/v2/folders/${ARCHIVE}`, {
    name: "Old",
    parent_id: DESIGNS,
  });
  expect(moved.body).toMatchObject({ name: "Old", parent_id: DESIGNS });
  const placed = await call(running, "PUT", `/api/v2/artifacts/${METRICS}/folder`, {
    folder_id: ARCHIVE,
  });
  expect(placed.body).toEqual({ artifact_id: METRICS, folder_id: ARCHIVE, issue_key: "CORE-20" });
  const after = await list(running);
  expect(after.find(({ id }) => id === ARCHIVE)?.documents).toEqual([METRICS]);
  expect(after.find(({ id }) => id === RESEARCH)?.documents).toEqual([]);
  expect(
    (await call(running, "PUT", `/api/v2/artifacts/${METRICS}/folder`, { folder_id: null })).status
  ).toBe(200);
  expect((await list(running)).flatMap(({ documents }) => documents)).not.toContain(METRICS);
  await clean(running);
});

test("a document whose address is past 1,024 bytes stays where it is, and a missing folder or document is 404", async () => {
  const { running } = folders();
  const refused = await call(running, "PUT", `/api/v2/artifacts/${LONG}/folder`, {
    folder_id: ARCHIVE,
  });
  expect(refused).toMatchObject({
    body: {
      code: "INVALID_FOLDER",
      error: expect.stringMatching(
        /^The document Rollout evidence has an address of \d+ bytes, past the graph's bound of 1024 bytes/u
      ),
    },
    status: 400,
  });
  expect((await list(running)).flatMap(({ documents }) => documents)).not.toContain(LONG);
  expect(
    (
      await call(running, "PUT", `/api/v2/artifacts/${ALICE_NOTES}/folder`, {
        folder_id: "019a2c01-0000-7000-8000-00000000ffff",
      })
    ).body
  ).toMatchObject({ code: "FOLDER_NOT_FOUND" });
  expect(
    (
      await call(running, "PUT", "/api/v2/artifacts/019a2c01-0000-7000-8000-00000000fffe/folder", {
        folder_id: null,
      })
    ).body
  ).toMatchObject({ code: "ARTIFACT_NOT_FOUND" });
  expect(
    (await call(running, "DELETE", "/api/v2/folders/019a2c01-0000-7000-8000-00000000ffff")).status
  ).toBe(404);
  expect(
    (await call(running, "GET", "/api/v2/folders?issue=CORE-404&limit=200&offset=0")).body
  ).toMatchObject({
    code: "ISSUE_NOT_FOUND",
  });
  await clean(running);
});

test("a deleted folder hands its folders and documents to the folder above it, and a closed issue refuses each write", async () => {
  const { running, world } = folders();
  const removed = await call(running, "DELETE", `/api/v2/folders/${INTERVIEWS}`);
  expect(removed.body).toMatchObject({
    moved_documents: [],
    moved_folders: [DECEMBER],
    parent_id: RESEARCH,
  });
  const after = await list(running);
  expect(after.find(({ id }) => id === DECEMBER)?.parent_id).toBe(RESEARCH);
  expect(after.find(({ id }) => id === DECEMBER)?.documents).toContain(ALICE_NOTES);
  const gone = await call(running, "DELETE", `/api/v2/folders/${DECEMBER}`);
  expect(gone.status).toBe(200);
  expect((await list(running)).find(({ id }) => id === RESEARCH)?.documents).toContain(ALICE_NOTES);

  changeIssueState(world, "CORE-20", { status: "done" });
  for (const [method, path, body] of [
    ["POST", "/api/v2/folders", { issue: "CORE-20", name: "Late" }],
    ["PATCH", `/api/v2/folders/${RESEARCH}`, { name: "Late" }],
    ["DELETE", `/api/v2/folders/${RESEARCH}`, undefined],
    ["PUT", `/api/v2/artifacts/${METRICS}/folder`, { folder_id: null }],
  ] as const) {
    expect((await call(running, method, path, body)).body).toMatchObject({ code: "ISSUE_CLOSED" });
  }
  await clean(running);
});
