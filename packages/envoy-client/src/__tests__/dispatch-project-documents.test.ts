import { beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { setImmediate as nextTurn } from "node:timers/promises";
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

const referenceUnknown = {
  code: "QUERY_KEY_UNKNOWN",
  error:
    'this route does not declare the query key "reference"; it declares limit, offset, issue, slug, include_deleted, include',
  key: "reference",
  declared: ["limit", "offset", "issue", "slug", "include_deleted", "include"],
};

let held: ArtifactV2[] = [];
let lists: string[] = [];
let refusesReference: (list: number) => boolean;
let beforeList: (list: number, signal: AbortSignal) => void | Promise<void>;
let countOf: (list: number, rows: number) => number;
let answerList: ((list: number) => Response | undefined) | undefined;
let answered: number;
let threeAnswered = Promise.withResolvers<void>();
let asking: number;
let mostAsking: number;

beforeEach(() => {
  held = [];
  lists = [];
  refusesReference = () => true;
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
  if (pathname !== LIST) {
    const [, id, version] = /^\/api\/v1\/artifacts\/([^/]+)(\/versions\/1)?$/.exec(pathname) ?? [];
    const row = held.find((candidate) => candidate.id === id);
    if (row === undefined) {
      return Response.json({ code: "ARTIFACT_NOT_FOUND", error: "not found" }, { status: 404 });
    }
    if (version !== undefined) {
      return new Response("stored", { headers: { "Content-Type": "text/plain" } });
    }
    return Response.json({
      ...row,
      versions: [
        {
          number: 1,
          named: false,
          summary: null,
          authors: [],
          created_at: row.created_at,
          size: 6,
        },
      ],
    });
  }
  lists.push(search.slice(1));
  const list = lists.length;
  const stated = answerList?.(list);
  if (stated !== undefined) return stated;
  const reference = searchParams.get("reference");
  if (reference !== null && refusesReference(list)) {
    return Response.json(referenceUnknown, { status: 400 });
  }
  mostAsking = Math.max(mostAsking, ++asking);
  try {
    await beforeList(list, request.signal);
  } finally {
    asking--;
  }
  if (++answered === 3) threeAnswered.resolve();
  const rows = held.filter(
    (row) =>
      (searchParams.get("include_deleted") === "true" || row.deleted_at === undefined) &&
      (reference === null || [row.id, row.slug, row.name].includes(reference))
  );
  const offset = Number(searchParams.get("offset"));
  const limit = Number(searchParams.get("limit"));
  return Response.json({
    items: rows.slice(offset, offset + limit),
    total: countOf(list, rows.length),
    limit,
    offset,
  });
}) as typeof fetch;

const client = (signal?: AbortSignal) =>
  new DispatchClient("http://dispatch.test", bearerCredential(TOKEN), stubDispatch, { signal });

const idsOf = (rows: readonly ArtifactV2[]) => rows.map((row) => row.id);

const remove = (...ids: readonly string[]) => {
  held = held.filter((row) => !ids.includes(row.id));
};

describe("listProjectDocuments against a server that does not declare reference=", () => {
  test.each([
    ["id", "id-2"],
    ["slug", "slug-2"],
    ["file name", "Name 2"],
  ])("finds the document of that %s in the whole list", async (_member, reference) => {
    held = documents(3);
    expect(idsOf(await client().listProjectDocuments("DSP", { reference }))).toEqual(["id-2"]);
    expect(lists).toEqual([
      `issue=none&reference=${reference.replace(" ", "+")}&limit=200&offset=0`,
      "issue=none&include_deleted=true&limit=200&offset=0",
    ]);
  });

  test("finds a match on a later page", async () => {
    held = documents(450);
    expect(idsOf(await client().listProjectDocuments("DSP", { reference: "Name 450" }))).toEqual([
      "id-450",
    ]);
    expect(lists.slice(1)).toEqual([
      "issue=none&include_deleted=true&limit=200&offset=0",
      "issue=none&include_deleted=true&limit=200&offset=199",
      "issue=none&include_deleted=true&limit=200&offset=398",
    ]);
  });

  test("keeps every match in the list's order", async () => {
    held = documents(5);
    held[1] = document(2, { name: "shared.md" });
    held[3] = document(4, { slug: "shared.md" });
    expect(idsOf(await client().listProjectDocuments("DSP", { reference: "shared.md" }))).toEqual([
      "id-2",
      "id-4",
    ]);
  });

  test("a deleted document stays invisible to a lookup that did not ask for deleted ones", async () => {
    held = [
      document(1, { ...deleted, name: "shared.md" }),
      document(2, { name: "shared.md" }),
      document(3, { ...deleted, name: "gone.md" }),
    ];
    const reader = client();
    expect(idsOf(await reader.listProjectDocuments("DSP", { reference: "shared.md" }))).toEqual([
      "id-2",
    ]);
    expect(await reader.listProjectDocuments("DSP", { reference: "gone.md" })).toEqual([]);
    expect(idsOf(await reader.listProjectDocuments("DSP"))).toEqual(["id-2"]);
    expect(
      idsOf(
        await reader.listProjectDocuments("DSP", { reference: "shared.md", includeDeleted: true })
      )
    ).toEqual(["id-1", "id-2"]);
  });

  test("takes the live lookup and the lookup with deleted documents from one list", async () => {
    held = documents(201);
    held[200] = document(201, { ...deleted, name: "gone.md" });
    const reader = client();
    expect(await reader.listProjectDocuments("DSP", { reference: "gone.md" })).toEqual([]);
    expect(
      await reader.listProjectDocuments("DSP", { reference: "gone.md", includeDeleted: true })
    ).toEqual([document(201, { ...deleted, name: "gone.md" })]);
    expect(lists).toEqual([
      "issue=none&reference=gone.md&limit=200&offset=0",
      "issue=none&include_deleted=true&limit=200&offset=0",
      "issue=none&include_deleted=true&limit=200&offset=199",
    ]);
  });

  test("matches nothing on an empty text", async () => {
    held = documents(3);
    expect(await client().listProjectDocuments("DSP", { reference: "" })).toEqual([]);
  });

  test("starts again without reference= when a later page is refused", async () => {
    held = Array.from({ length: 250 }, (_, index) => document(index + 1, { name: "shared.md" }));
    held[0] = document(1);
    refusesReference = (list) => list === 2;
    const found = await client().listProjectDocuments("DSP", { reference: "shared.md" });
    expect(idsOf(found)).toEqual(Array.from({ length: 249 }, (_, index) => `id-${index + 2}`));
    expect(lists).toEqual([
      "issue=none&reference=shared.md&limit=200&offset=0",
      "issue=none&reference=shared.md&limit=200&offset=199",
      "issue=none&include_deleted=true&limit=200&offset=0",
      "issue=none&include_deleted=true&limit=200&offset=199",
    ]);
  });

  test.each([
    [400, "INVALID_QUERY", "reference"],
    [400, "QUERY_KEY_UNKNOWN", "issue"],
    [400, "QUERY_KEY_UNKNOWN", null],
    [404, "PROJECT_NOT_FOUND", null],
    [422, "QUERY_KEY_UNKNOWN", "reference"],
    [500, "INTERNAL", null],
  ])("passes on a %i %s that names key %s", async (status, code, key) => {
    held = documents(3);
    answerList = () => Response.json({ code, error: "refused", key }, { status });
    await expect(
      client().listProjectDocuments("DSP", { reference: "slug-2" })
    ).rejects.toMatchObject({ name: "DispatchServiceError", status, code, message: "refused" });
    expect(lists).toHaveLength(1);
  });

  test("asks a server that declares reference= once", async () => {
    held = documents(450);
    refusesReference = () => false;
    expect(idsOf(await client().listProjectDocuments("DSP", { reference: "Name 450" }))).toEqual([
      "id-450",
    ]);
    expect(lists).toEqual(["issue=none&reference=Name+450&limit=200&offset=0"]);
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

  test("reads the matches again on a server that declares reference=", async () => {
    refusesReference = () => false;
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

describe("dispatch doc-read against a server that does not declare reference=", () => {
  test("a name no document has is refused with the live documents' count, from one list", async () => {
    held = [...documents(201), document(202, deleted)];
    const { code, stdout } = await readDocument("absent.md");
    expect(code).not.toBe(0);
    expect(stdout).toContain('document "absent.md" not found by slug');
    expect(stdout).toContain("this project's 201 documents and files include: slug-201 (Name 201)");
    expect(lists).toEqual([
      "issue=none&reference=absent.md&limit=200&offset=0",
      "issue=none&include_deleted=true&limit=200&offset=0",
      "issue=none&include_deleted=true&limit=200&offset=199",
    ]);
  });

  test("a deleted document does not make the name of a live one ambiguous", async () => {
    held = [document(1, { ...deleted, name: "shared.bin" }), document(2, { name: "shared.bin" })];
    const { code, stdout } = await readDocument("shared.bin");
    expect(code, stdout).toBe(0);
    expect(stdout).toContain("File shared.bin: text/plain, version 1");
  });

  test("a name is not called absent when the list kept changing", async () => {
    held = documents(230);
    beforeList = () => {
      if (lists.at(-1)?.endsWith("&offset=199")) held.shift();
    };
    const { code, stdout } = await readDocument("absent.md");
    expect(code).not.toBe(0);
    expect(stdout).toContain("documents changed during each of 3 readings");
    expect(stdout).not.toContain("not found");
  });
});

test("a name is not called absent when its deleted documents kept changing on a server that declares reference=", async () => {
  refusesReference = () => false;
  held = documents(210).map((file) => ({ ...file, ...deleted, name: "absent.md" }));
  beforeList = () => {
    if (lists.at(-1)?.endsWith("&offset=199")) held.shift();
  };
  const { code, stdout } = await readDocument("absent.md");
  expect(code).not.toBe(0);
  expect(stdout).toContain("documents changed during each of 3 readings");
  expect(stdout).not.toContain("not found");
});
