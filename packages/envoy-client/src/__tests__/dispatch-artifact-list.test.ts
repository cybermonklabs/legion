import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import type { ArtifactBlock, ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { artifactListAnswer, listsArtifacts } from "../../test/artifact-list";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { AsOfNotAnswered, DispatchClient, DispatchEmptyPathError } from "../dispatch-http";
import { readPictures } from "../dispatch-picture-tools";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-artifact-list");

const TOKEN = fixtureSecret("dsp");
const CUT = "2026-12-01T00:00:00Z";
const AT = "2026-11-24T00:00:00Z";

const artifact = (number: number, stated: Partial<ArtifactV2> = {}): ArtifactV2 => ({
  id: `id-${number}`,
  issue_key: null,
  project: "DSP",
  session_id: null,
  ref_key: `DSP/slug-${number}`,
  slug: `slug-${number}`,
  name: `Name ${number}`,
  kind: "doc",
  primary: false,
  created_by: { kind: "session", id: "ses-0" },
  created_at: AT,
  latest_version: 1,
  latest_version_at: AT,
  latest_version_size: 6,
  version_count: 1,
  unsettled: null,
  ...stated,
});

const artifacts = (count: number) =>
  Array.from({ length: count }, (_, index) => artifact(index + 1));

const deleted = {
  deleted_at: "2026-11-29T08:00:00Z",
  deleted_by: { kind: "session", id: "ses-other" },
} as const;

const GONE = {
  code: "ARTIFACT_DELETED",
  error: "artifact slug-1 (Name 1) was deleted by session ses-other at 2026-11-29T08:00:00Z",
};

const block = (id: string): ArtifactBlock => ({ id, type: "paragraph", from: 0, to: 5 });

let held: ArtifactV2[] = [];
let blocks: Record<string, ArtifactBlock[]> = {};
let requests: string[] = [];
let answer: (request: number, url: URL) => Response | undefined;

beforeEach(() => {
  held = [];
  blocks = {};
  requests = [];
  answer = () => undefined;
});

const stubDispatch = (async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const url = new URL(request.url);
  if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
  init?.signal?.throwIfAborted();
  requests.push(`${request.method} ${url.pathname}${url.search}`);
  const stated = answer(requests.length, url);
  if (stated !== undefined) return stated;
  if (listsArtifacts(url)) {
    const listed = artifactListAnswer(url, held, blocks);
    const cut = url.searchParams.get("as_of");
    if (cut !== null) listed.headers.set(DISPATCH_AS_OF_HEADER, cut);
    return listed;
  }
  const [, id] = /^\/api\/v2\/artifacts\/([^/]+)$/.exec(url.pathname) ?? [];
  const named = held.find((candidate) => candidate.id === id);
  return named?.deleted_at === undefined
    ? Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 })
    : Response.json(GONE, { status: 410 });
}) as typeof fetch;

const client = (signal?: AbortSignal, url = "http://dispatch.test") =>
  new DispatchClient(url, bearerCredential(TOKEN), stubDispatch, { signal });

describe("a whole list of artifacts", () => {
  test("reads an issue's artifacts in pages, the deleted ones when asked", async () => {
    held = [...artifacts(250), artifact(251, deleted)].map((row) => ({
      ...row,
      issue_key: "DSP-1",
    }));
    const reader = client();
    expect(await reader.listIssueArtifacts("DSP-1")).toHaveLength(250);
    expect(await reader.listIssueArtifacts("DSP-1", {}, { includeDeleted: true })).toHaveLength(
      251
    );
    expect(requests).toEqual([
      "GET /api/v2/issues/DSP-1/artifacts?limit=200&offset=0",
      "GET /api/v2/issues/DSP-1/artifacts?limit=200&offset=199",
      "GET /api/v2/issues/DSP-1/artifacts?include_deleted=true&limit=200&offset=0",
      "GET /api/v2/issues/DSP-1/artifacts?include_deleted=true&limit=200&offset=199",
    ]);
  });

  test("says which issue's documents kept changing", async () => {
    answer = (request) =>
      Response.json({ items: artifacts(request % 2 === 1 ? 200 : 1), total: 201 });
    await expect(client().listIssueArtifacts("DSP-1")).rejects.toThrow(
      "The list of issue DSP-1's documents changed during each of 3 readings, so this command did not read all of it. Run the command again."
    );
    expect(requests).toHaveLength(6);
  });

  test("holds each page to the cut and tells what each leaves out", async () => {
    held = artifacts(401);
    const answeredAt: string[] = [];
    const absent: (readonly string[])[] = [];
    answer = (_request, url) => {
      const page = artifactListAnswer(url, held);
      const offset = url.searchParams.get("offset");
      page.headers.set(DISPATCH_AS_OF_HEADER, CUT);
      if (offset !== "0") page.headers.set(DISPATCH_AS_OF_ABSENT_HEADER, `/items/${offset}/kind`);
      return page;
    };
    const listed = await client().listProjectDocuments(
      "DSP",
      {},
      {
        asOf: CUT,
        answeredAt: (cut) => answeredAt.push(cut),
        absent: (pointers) => absent.push(pointers),
      }
    );
    expect(listed).toHaveLength(401);
    expect(requests[0]).toBe(
      `GET /api/v2/projects/DSP/artifacts?issue=none&limit=200&offset=0&as_of=${encodeURIComponent(CUT)}`
    );
    expect(answeredAt).toEqual([CUT, CUT, CUT]);
    expect(absent.flat().sort()).toEqual(["/items/199/kind", "/items/398/kind"]);
  });

  test("refuses a later page that does not say that it stands at the cut", async () => {
    held = artifacts(201);
    answer = (request, url) => (request === 2 ? artifactListAnswer(url, held) : undefined);
    await expect(client().listProjectDocuments("DSP", {}, { asOf: CUT })).rejects.toBeInstanceOf(
      AsOfNotAnswered
    );
    expect(requests).toHaveLength(2);
  });
});

const OWNERS = [
  {
    owner: "issue",
    list: "/api/v2/issues/DSP-1/artifacts?",
    of: { issue_key: "DSP-1" },
    read: (name: string, read = {}) => client().getIssueArtifact("DSP-1", name, read),
    readBlocks: (name: string) => client().issueArtifactBlocks("DSP-1", name),
  },
  {
    owner: "project",
    list: "/api/v2/projects/DSP/artifacts?issue=none&",
    of: {},
    read: (name: string, read = {}) => client().getProjectArtifact("DSP", name, read),
    readBlocks: (name: string) => client().projectArtifactBlocks("DSP", name),
  },
] as const;

for (const { owner, list, of, read, readBlocks } of OWNERS) {
  describe(`an artifact of a ${owner} by its name`, () => {
    test("is the one at that slug before the one of that file name", async () => {
      held = [artifact(1, { ...of, name: "guide" }), artifact(2, { ...of, slug: "guide" })];
      expect(await read("guide")).toEqual(held[1] as ArtifactV2);
      expect(requests).toEqual([`GET ${list}slug=guide&include_deleted=true`]);
    });

    test("is a file at that slug", async () => {
      held = [artifact(1, { ...of, kind: "image", slug: "shot-png" })];
      expect(await read("shot-png")).toEqual(held[0] as ArtifactV2);
    });

    test("is the one document of that file name", async () => {
      held = [artifact(1, of), artifact(2, { ...of, name: "the guide.md" })];
      expect(await read("the guide.md")).toEqual(held[1] as ArtifactV2);
      expect(requests).toEqual([`GET ${list}slug=the+guide.md&include_deleted=true`]);
    });

    test("is refused where several documents have that file name, naming at most eight", async () => {
      held = artifacts(9).map((row) => ({ ...row, ...of, name: "shared.md" }));
      await expect(read("shared.md")).rejects.toMatchObject({
        code: "ARTIFACT_REFERENCE_AMBIGUOUS",
        status: 400,
        message: `"shared.md" names 9 documents on this ${owner}; use a slug: ${[1, 2, 3, 4, 5, 6, 7, 8].map((number) => `slug-${number} (shared.md)`).join(", ")}`,
      });
    });

    test("is refused where nothing has that name", async () => {
      held = [artifact(1, of)];
      await expect(read("absent.md")).rejects.toMatchObject({
        code: "ARTIFACT_NOT_FOUND",
        status: 404,
        message: 'document "absent.md" not found by slug',
      });
    });

    test("is refused in Dispatch's words where it was deleted", async () => {
      held = [artifact(1, { ...of, ...deleted })];
      await expect(read("slug-1")).rejects.toMatchObject({
        code: GONE.code,
        status: 410,
        message: GONE.error,
      });
      expect(requests[1]).toBe("GET /api/v2/artifacts/id-1");
    });

    test("tells that it is retired, which only its slug finds", async () => {
      held = [artifact(1, { ...of, retired: true, name: "old.md" })];
      let retired = 0;
      const told = { retired: () => retired++ };
      expect(await read("slug-1", told)).toEqual(held[0] as ArtifactV2);
      expect(retired).toBe(1);
      await expect(read("old.md", told)).rejects.toMatchObject({ status: 404 });
      expect(retired).toBe(1);
    });

    test("is read at a cut, a deleted one too", async () => {
      held = [artifact(1, { ...of, ...deleted })];
      await expect(read("slug-1", { asOf: CUT })).rejects.toMatchObject({ status: 410 });
      const at = `as_of=${encodeURIComponent(CUT)}`;
      expect(requests).toEqual([
        `GET ${list}slug=slug-1&include_deleted=true&${at}`,
        `GET /api/v2/artifacts/id-1?${at}`,
      ]);
    });

    test.each(["", "..", " "])("sends nothing for %p, which names nothing", async (name) => {
      await expect(read(name)).rejects.toBeInstanceOf(DispatchEmptyPathError);
      await expect(read(name)).rejects.toThrow(`${list.split("?")[0]}/{`);
      expect(requests).toEqual([]);
    });

    test("gives its blocks in one request", async () => {
      held = [artifact(1, { ...of, name: "guide.md" })];
      blocks = { "id-1": [block("b-1"), block("b-2")] };
      expect(await readBlocks("guide.md")).toEqual(blocks["id-1"] as ArtifactBlock[]);
      expect(requests).toEqual([`GET ${list}slug=guide.md&include_deleted=true&include=blocks`]);
    });

    test("has no blocks where it is a file", async () => {
      held = [artifact(1, { ...of, kind: "file" })];
      await expect(readBlocks("slug-1")).rejects.toMatchObject({
        code: "NOT_DOCUMENT",
        message: "artifact is not a document",
      });
    });
  });
}

describe("a file of an agent's conversation by its slug", () => {
  test("is the one row of the list", async () => {
    held = [artifact(1, { session_id: "ses-9", kind: "image", slug: "shot-png" })];
    expect(await client().getAgentArtifact("ses-9", "shot-png")).toEqual(held[0] as ArtifactV2);
    expect(requests).toEqual(["GET /api/v2/agents/ses-9/artifacts?slug=shot-png"]);
  });

  test("is the one at that slug before the one of that file name", async () => {
    const of = { session_id: "ses-9", kind: "image" } as const;
    const items = [
      artifact(1, { ...of, name: "shot-png" }),
      artifact(2, { ...of, slug: "shot-png" }),
    ];
    answer = () => Response.json({ items, total: 2, limit: 50, offset: 0 });
    expect(await client().getAgentArtifact("ses-9", "shot-png")).toEqual(items[1] as ArtifactV2);
  });

  test("is read at its own address at a cut", async () => {
    answer = () => Response.json({ id: "id-1" }, { headers: { [DISPATCH_AS_OF_HEADER]: CUT } });
    await client().getAgentArtifact("ses-9", "shot-png", { asOf: CUT });
    expect(requests).toEqual([
      `GET /api/v1/agents/ses-9/artifacts/shot-png?as_of=${encodeURIComponent(CUT)}`,
    ]);
  });

  test("is refused where the conversation holds no such file", async () => {
    await expect(client().getAgentArtifact("ses-9", "shot-png")).rejects.toMatchObject({
      code: "ARTIFACT_NOT_FOUND",
      status: 404,
      message: "artifact not found",
    });
  });
});

const PNG = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
  "base64"
);

describe("the pictures a text names", () => {
  const version = (number: number, stated: object = {}) => ({
    number,
    named: false,
    summary: null,
    authors: [],
    created_at: AT,
    size: PNG.length,
    mime: "image/png",
    ...stated,
  });

  beforeEach(() => {
    held = [artifact(1, { kind: "image", slug: "shot-png", name: "shot.png", version_count: 2 })];
    answer = (_request, url) => {
      if (url.pathname === "/api/v2/artifacts/id-1/versions/1") {
        return new Response(PNG, { headers: { "Content-Type": "image/png" } });
      }
      const number = url.searchParams.get("version");
      if (number === null) return undefined;
      const selected = [version(1), version(2, { mime: "image/tiff" })][Number(number) - 1];
      return selected === undefined
        ? Response.json({ code: "VERSION_NOT_FOUND", error: "no such version" }, { status: 404 })
        : Response.json({ ...held[0], selected_version: selected });
    };
  });

  test("are judged by the version that each names, and one request finds each picture", async () => {
    const address = "dispatch://DSP/artifact/shot-png";
    const read = await readPictures(client(), [`${address}@v1`, `${address}@v2`, `${address}@v3`]);
    expect(read.images).toHaveLength(1);
    expect(read.lines.slice(1)).toEqual([
      `- image 1: ${address}@v1 (shot.png, image/png, ${PNG.length} bytes)`,
      `- not shown: ${address}@v2 (shot.png is image/tiff, not a PNG, JPEG, GIF or WebP a model is shown)`,
      `- not shown: ${address}@v3 (shot.png has no version 3)`,
    ]);
    expect(requests).toEqual([
      "GET /api/v2/projects/DSP/artifacts?issue=none&slug=shot-png&include_deleted=true",
      "GET /api/v2/artifacts/id-1?version=1&include=text",
      "GET /api/v2/artifacts/id-1/versions/1",
      "GET /api/v2/artifacts/id-1?version=2&include=text",
      "GET /api/v2/artifacts/id-1?version=3&include=text",
    ]);
  });
});

async function dispatch(...argv: string[]): Promise<{ code: number; stdout: string }> {
  const stateDir = makeDirectory();
  let stdout = "";
  const write = (text: string) => {
    stdout += text;
  };
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: "http://127.0.0.1:9",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: write,
      stderr: write,
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl: stubDispatch,
    }
  );
  return { code, stdout };
}

describe("dispatch doc-read of a project's document", () => {
  const read = (name: string) => dispatch("doc-read", "--project", "DSP", "--artifact", name);

  test("a name that no document has is refused with the live documents' count", async () => {
    held = [...artifacts(201), artifact(202, deleted)].map((row) => ({ ...row, kind: "file" }));
    const { code, stdout } = await read("absent.md");
    expect(code).not.toBe(0);
    expect(stdout).toContain('document "absent.md" not found by slug');
    expect(stdout).toContain("this project's 201 documents and files include: slug-201 (Name 201)");
  });

  test("the line of a retired document names its latest version", async () => {
    held = [artifact(1, { retired: true, latest_version: 7, version_count: 7 })];
    answer = (_request, url) => {
      if (url.searchParams.get("include") === "text") {
        return Response.json({
          ...held[0],
          markdown: "Old text.",
          token: "sha256:old",
          version: 7,
        });
      }
      return url.pathname === "/api/v1/artifacts/id-1/asks" ? Response.json([]) : undefined;
    };
    const { code, stdout } = await read("slug-1");
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("Old text.");
    expect(stdout).toContain("the latest at dispatch://DSP/artifact/slug-1@v7");
  });
});
