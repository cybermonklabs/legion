import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { setImmediate as nextTurn } from "node:timers/promises";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { bearerCredential } from "../bearer";
import { runDispatchCli } from "../dispatch-cli";
import { DispatchClient } from "../dispatch-http";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-project-documents");

const TOKEN = fixtureSecret("dsp");
const LIST = "/api/v2/projects/DSP/artifacts";

const document = (number: number, stated: Partial<ArtifactV2> = {}): ArtifactV2 => ({
  id: `id-${number}`,
  issue_key: null,
  project: "DSP",
  session_id: null,
  ref_key: `DSP/slug-${number}`,
  slug: `slug-${number}`,
  name: `Name ${number}`,
  kind: "file",
  primary: false,
  created_by: { kind: "session", id: "ses-0" },
  created_at: "2026-11-24T00:00:00Z",
  latest_version: 1,
  latest_version_at: "2026-11-24T00:00:00Z",
  latest_version_size: 6,
  version_count: 1,
  unsettled: null,
  ...stated,
});

const documents = (count: number) =>
  Array.from({ length: count }, (_, index) => document(index + 1));

const deleted = {
  deleted_at: "2026-11-29T08:00:00Z",
  deleted_by: { kind: "session", id: "ses-other" },
} as const;

const firstVersion = {
  number: 1,
  named: false,
  summary: null,
  authors: [],
  created_at: "2026-11-24T00:00:00Z",
  size: 6,
};

let held: ArtifactV2[] = [];
let requests: string[] = [];
let lists: string[] = [];
let beforeList: (list: number, signal: AbortSignal) => void | Promise<void>;
let countOf: (list: number, rows: number) => number;
let answerList: ((list: number) => Response | undefined) | undefined;
let answered: number;
let threeAnswered = Promise.withResolvers<void>();
let asking: number;
let mostAsking: number;

beforeEach(() => {
  held = [];
  requests = [];
  lists = [];
  beforeList = () => {};
  countOf = (_list, rows) => rows;
  answerList = undefined;
  answered = 0;
  threeAnswered = Promise.withResolvers();
  asking = 0;
  mostAsking = 0;
});

const stubDispatch = (async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const { pathname, search, searchParams } = new URL(request.url);
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  requests.push(`${request.method} ${pathname}${search}`);
  const rowsAsked = () =>
    held.filter(
      (row) => searchParams.get("include_deleted") === "true" || row.deleted_at === undefined
    );
  if (pathname !== LIST) {
    const [, id, version] =
      /^\/api\/v2\/artifacts\/([^/]+)(\/versions(?:\/1)?)?$/.exec(pathname) ?? [];
    const row = held.find((candidate) => candidate.id === id);
    if (row === undefined) {
      return Response.json({ code: "ARTIFACT_NOT_FOUND", error: "not found" }, { status: 404 });
    }
    if (version === "/versions/1") {
      return new Response("stored", { headers: { "Content-Type": "text/plain" } });
    }
    return Response.json(
      version === undefined ? row : { items: [firstVersion], total: 1, limit: 200, offset: 0 }
    );
  }
  lists.push(search.slice(1));
  const list = lists.length;
  const stated = answerList?.(list);
  if (stated !== undefined) return stated;
  const reference = searchParams.get("reference");
  const slug = searchParams.get("slug");
  mostAsking = Math.max(mostAsking, ++asking);
  try {
    await beforeList(list, request.signal);
  } finally {
    asking--;
  }
  if (++answered === 3) threeAnswered.resolve();
  const rows = rowsAsked().filter(
    (row) =>
      (reference === null || [row.id, row.slug, row.name].includes(reference)) &&
      (slug === null || row.slug === slug)
  );
  const offset = Number(searchParams.get("offset"));
  const limit = Number(searchParams.get("limit"));
  const cut = searchParams.get("as_of");
  return Response.json(
    {
      items: rows.slice(offset, offset + limit),
      total: countOf(list, rows.length),
      limit,
      offset,
    },
    cut === null ? {} : { headers: { [DISPATCH_AS_OF_HEADER]: cut } }
  );
}) as typeof fetch;

const client = (signal?: AbortSignal) =>
  new DispatchClient("http://dispatch.test", bearerCredential(TOKEN), stubDispatch, { signal });

const idsOf = (rows: readonly { readonly id: string }[]) => rows.map((row) => row.id);

const remove = (...ids: readonly string[]) => {
  held = held.filter((row) => !ids.includes(row.id));
};

describe("listProjectDocuments of one reference", () => {
  test.each([
    ["id", "id-2"],
    ["slug", "slug-2"],
    ["file name", "Name 2"],
  ])("finds the document of that %s in one list", async (_member, reference) => {
    held = documents(450);
    expect(idsOf(await client().listProjectDocuments("DSP", { reference }))).toEqual(["id-2"]);
    expect(lists).toEqual([
      `issue=none&reference=${reference.replace(" ", "+")}&limit=200&offset=0`,
    ]);
  });

  test("lists all at a past time, where Dispatch looks up no reference, for the caller to pick from", async () => {
    held = documents(5);
    held[1] = document(2, { name: "shared.md" });
    held[3] = document(4, { slug: "shared.md" });
    const found = await client().listProjectDocuments(
      "DSP",
      { reference: "shared.md" },
      { asOf: "2026-11-25T00:00:00Z" }
    );
    expect(idsOf(found)).toEqual(["id-1", "id-2", "id-3", "id-4", "id-5"]);
    expect(lists).toEqual(["issue=none&limit=200&offset=0&as_of=2026-11-25T00%3A00%3A00Z"]);
  });
});

describe("listProjectDocuments of a list that changes while it is read", () => {
  test("holds each document once where a page ends on it", async () => {
    held = documents(200);
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(200)));
    expect(idsOf(await client().listProjectDocuments("DSP", { reference: "Name 200" }))).toEqual([
      "id-200",
    ]);
  });

  test("reads again when a document leaves the part already read", async () => {
    held = documents(201);
    beforeList = (list) => {
      if (list === 2) remove("id-1");
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(
      idsOf(documents(201).slice(1))
    );
    expect(lists).toEqual([
      "issue=none&limit=200&offset=0",
      "issue=none&limit=200&offset=199",
      "issue=none&limit=200&offset=0",
      "issue=none&limit=200&offset=199",
    ]);
  });

  test("reads again when the next page is empty", async () => {
    held = documents(201);
    beforeList = (list) => {
      if (list === 2) remove("id-1", "id-2");
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(
      idsOf(documents(201).slice(2))
    );
    expect(lists).toEqual([
      "issue=none&limit=200&offset=0",
      "issue=none&limit=200&offset=199",
      "issue=none&limit=200&offset=0",
    ]);
  });

  test("reads again when a document leaves between the last two of four pages", async () => {
    held = documents(650);
    beforeList = async (list) => {
      if (list !== 4) return;
      await threeAnswered.promise;
      remove("id-1");
      held.push(document(651));
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(
      idsOf(documents(651).slice(1))
    );
    expect(lists).toEqual([
      "issue=none&limit=200&offset=0",
      "issue=none&limit=200&offset=199",
      "issue=none&limit=200&offset=398",
      "issue=none&limit=200&offset=597",
      "issue=none&limit=200&offset=0",
      "issue=none&limit=200&offset=199",
      "issue=none&limit=200&offset=398",
      "issue=none&limit=200&offset=597",
    ]);
  });

  test("reads again when one document leaves and another arrives, so the total stays", async () => {
    held = documents(201);
    beforeList = (list) => {
      if (list !== 2) return;
      remove("id-1");
      held.push(document(202));
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(
      idsOf(documents(202).slice(1))
    );
  });

  test("reads the matches of a reference again", async () => {
    const shared = documents(203).map((file) => ({ ...file, name: "shared.bin" }));
    held = shared.slice(0, 202);
    beforeList = (list) => {
      if (list !== 2) return;
      remove("id-1", "id-2");
      held.push(...shared.slice(202));
    };
    expect(await client().listProjectDocuments("DSP", { reference: "shared.bin" })).toEqual(
      shared.slice(2)
    );
  });

  test("reads on past a total that is too low", async () => {
    held = documents(201);
    countOf = () => 199;
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(201)));
    expect(lists).toHaveLength(2);
  });

  test("reads on past a full last page after the first one", async () => {
    held = documents(400);
    countOf = () => 398;
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(400)));
    expect(lists).toHaveLength(3);
  });

  test("reads again when only the last of three pages gives another total", async () => {
    held = documents(450);
    countOf = (list, rows) => (list === 3 ? rows + 1 : rows);
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(450)));
    expect(lists).toHaveLength(6);
  });

  test("reads again when a page in the middle lacks a document and both neighbours meet it", async () => {
    held = documents(450);
    answerList = (list) =>
      list === 2
        ? Response.json({
            items: documents(399)
              .slice(199)
              .filter(({ id }) => id !== "id-300"),
            total: 450,
            limit: 200,
            offset: 199,
          })
        : undefined;
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(450)));
    expect(lists).toHaveLength(6);
  });

  test("reads again when two pages give different totals", async () => {
    held = documents(201);
    beforeList = (list) => {
      if (list === 2) held.push(document(202));
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(202)));
    expect(lists).toHaveLength(4);
  });

  test("reads again when a later page is empty and the total stayed", async () => {
    held = documents(201);
    countOf = (list, rows) => (list <= 2 ? 201 : rows);
    beforeList = (list) => {
      if (list === 2) remove("id-1", "id-2");
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(
      idsOf(documents(201).slice(2))
    );
    expect(lists).toHaveLength(3);
  });

  test("reads again when a page is short before the last one, though the next one meets it", async () => {
    held = documents(150);
    countOf = () => 210;
    const restored = [...documents(210).slice(160), ...documents(160)];
    beforeList = (list) => {
      if (list === 2) held = restored;
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(restored));
    expect(lists).toHaveLength(4);
  });

  test.each([
    [
      "two documents change places",
      201,
      () => [...held.slice(-1), ...held.slice(1, -1), ...held.slice(0, 1)],
    ],
    [
      "a document takes the place of one that left",
      202,
      () => [...held.slice(-1), ...held.slice(1, -1)],
    ],
  ])("reads again when, across a page edge, %s", async (_change, counted, moved) => {
    held = documents(202);
    countOf = (list, rows) => (list <= 2 ? counted : rows);
    beforeList = (list) => {
      if (list === 2) held = moved();
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(held));
    expect(lists).toHaveLength(4);
  });

  test("fails after three readings that each changed", async () => {
    held = documents(210);
    beforeList = (list) => {
      if (list % 2 === 0) remove(`id-${list}`);
    };
    await expect(client().listProjectDocuments("DSP")).rejects.toThrow(
      "The list of project DSP's documents changed during each of 3 readings, so this command did not read all of it. Run the command again."
    );
    expect(lists).toHaveLength(6);
  });
});

describe("listProjectDocuments reads the pages after the first together", () => {
  let stopped: number;
  const untilStopped = async (signal: AbortSignal) => {
    const { promise, reject } = Promise.withResolvers<void>();
    signal.addEventListener("abort", () => {
      stopped++;
      reject(signal.reason);
    });
    await promise;
  };

  beforeEach(() => {
    stopped = 0;
  });

  test("sees a document leave while the second page is out and the later ones are in", async () => {
    held = documents(650);
    beforeList = async (list) => {
      if (list !== 2) return;
      await threeAnswered.promise;
      remove("id-1");
      held.push(document(651));
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(
      idsOf(documents(651).slice(1))
    );
    expect(lists).toHaveLength(8);
  });

  test("keeps the list's order when the second page comes last", async () => {
    held = documents(650);
    beforeList = async (list) => {
      if (list === 2) await threeAnswered.promise;
    };
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(650)));
    expect(lists).toHaveLength(4);
  });

  test("asks for four pages at a time and no more", async () => {
    held = documents(2702);
    beforeList = () => nextTurn();
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(documents(2702)));
    expect(lists).toHaveLength(14);
    expect(mostAsking).toBe(4);
  });

  test.each([
    [0, 1],
    [199, 1],
    [200, 2],
  ])("reads a list of %i documents in %i requests", async (count, requests) => {
    held = documents(count);
    expect(await client().listProjectDocuments("DSP")).toHaveLength(count);
    expect(lists).toHaveLength(requests);
  });

  test("fails with the error of one page and stops the others", async () => {
    held = documents(900);
    answerList = (list) =>
      list === 4
        ? Response.json({ code: "INTERNAL", error: "refused" }, { status: 500 })
        : undefined;
    beforeList = async (list, signal) => {
      if (list > 1) await untilStopped(signal);
    };
    await expect(client().listProjectDocuments("DSP")).rejects.toMatchObject({
      name: "DispatchServiceError",
      status: 500,
      message: "refused",
    });
    await nextTurn();
    expect(stopped).toBe(3);
    expect(lists).toHaveLength(5);
  });

  test("stops every page in flight when the command is stopped", async () => {
    held = documents(900);
    const command = new AbortController();
    beforeList = async (list, signal) => {
      if (list === 1) return;
      const stop = untilStopped(signal);
      if (list === 5) command.abort(new Error("the command was stopped"));
      await stop;
    };
    await expect(client(command.signal).listProjectDocuments("DSP")).rejects.toThrow(
      "the command was stopped"
    );
    expect(stopped).toBe(4);
  });
});

async function readDocument(name: string): Promise<{ code: number; stdout: string }> {
  const stateDir = makeDirectory();
  let stdout = "";
  const write = (text: string) => {
    stdout += text;
  };
  const code = await runDispatchCli(
    ["doc-read", "--project", "DSP", "--artifact", name],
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

describe("dispatch doc-read of a project's document by name", () => {
  test("a name no document has is refused with the live documents' count", async () => {
    held = [...documents(201), document(202, deleted)];
    const { code, stdout } = await readDocument("absent.md");
    expect(code).not.toBe(0);
    expect(stdout).toContain('document "absent.md" not found by slug');
    expect(stdout).toContain("this project's 201 documents and files include: slug-201 (Name 201)");
    expect(lists[0]).toBe("issue=none&include_deleted=true&slug=absent.md&limit=200&offset=0");
  });

  test("a file is read from its row with no read by id, and a deleted one of that name is not ambiguous", async () => {
    held = [document(1, { ...deleted, name: "shared.bin" }), document(2, { name: "shared.bin" })];
    const { code, stdout } = await readDocument("shared.bin");
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("File shared.bin: text/plain, version 1");
    expect(requests).toEqual([
      `GET ${LIST}?issue=none&include_deleted=true&slug=shared.bin&limit=200&offset=0`,
      `GET ${LIST}?issue=none&reference=shared.bin&limit=200&offset=0`,
      "GET /api/v2/artifacts/id-2/versions?limit=200&offset=0",
      "GET /api/v2/artifacts/id-2/versions/1",
    ]);
  });
});

test("a name is not called absent when its deleted documents kept changing", async () => {
  held = documents(210).map((file) => ({ ...file, ...deleted, name: "absent.md" }));
  beforeList = () => {
    if (lists.at(-1)?.endsWith("&offset=199")) held.shift();
  };
  const { code, stdout } = await readDocument("absent.md");
  expect(code).not.toBe(0);
  expect(stdout).toContain("documents changed during each of 3 readings");
  expect(stdout).not.toContain("not found");
});
