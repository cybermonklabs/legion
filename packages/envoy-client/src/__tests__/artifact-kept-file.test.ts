import { beforeEach, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { TEXT_REFUSAL_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("artifact-kept-file");

const CREDENTIAL = fixtureSecret("dsp");

interface StoredDocument {
  readonly id: string;
  name: string;
  readonly slug: string;
  readonly versions: string[];
  live: string;
  comments: number;
}

interface Upload {
  readonly name: string;
  readonly text: string;
  readonly precondition: { readonly document: string } | undefined;
}

let documents: StoredDocument[] = [];
let uploads: Upload[] = [];
let stateDir = "";
let afterUpload: () => void = () => {};
let textReadsFail = false;
let owner: "issue" | "project" = "issue";

const tokenOf = (text: string, comments = 0) =>
  `sha256:${createHash("sha256")
    .update(text + "\0".repeat(comments))
    .digest("hex")}`;

const refusal = (status: number, code: string, error: string, headers: HeadersInit = {}) =>
  Response.json({ code, error }, { status, headers });

const TWO_BLOCKS_ONE_ID =
  '# Plan\n\n:::callout{#same kind="note"}\nOne.\n:::\n\n:::callout{#same kind="note"}\nTwo.\n:::\n';

function newDocumentRefusal(text: string): Response | undefined {
  const ids = [...text.matchAll(/^:::\w+\{#(\w+)/gm)].map(([, id]) => id);
  return new Set(ids).size === ids.length
    ? undefined
    : refusal(400, "INVALID_MARKDOWN", "two blocks have the id same", {
        [TEXT_REFUSAL_HEADER]: "text",
      });
}

const versionOf = (number: number) => ({
  number,
  named: false,
  summary: null,
  authors: [{ kind: "session", id: "ses-0" }],
  created_at: "2026-11-24T00:00:00Z",
});

const artifactOf = (document: StoredDocument) => ({
  id: document.id,
  issue_key: owner === "issue" ? "DSP-1" : null,
  project: "DSP",
  session_id: null,
  slug: document.slug,
  name: document.name,
  kind: "doc",
  primary: false,
  created_by: { kind: "session", id: "ses-0" },
  created_at: "2026-11-24T00:00:00Z",
  versions: document.versions.map((_text, index) => versionOf(index + 1)),
});

function store({ name, text, precondition }: Upload): Response {
  uploads.push({ name, text, precondition });
  let document = documents.find((held) => held.name === name || held.slug === name);
  if (document === undefined) {
    if (precondition !== undefined) {
      return refusal(
        409,
        "PRECONDITION_FAILED",
        `"${name}" has no token for an upload to name: send it again naming no token`
      );
    }
    document = {
      id: `doc-${documents.length + 1}`,
      name,
      slug: name.replaceAll(".", "-"),
      versions: [],
      live: "",
      comments: 0,
    };
    documents.push(document);
  } else if (
    precondition !== undefined &&
    precondition.document !== tokenOf(document.live, document.comments)
  ) {
    return refusal(409, "PRECONDITION_FAILED", "document edit precondition failed");
  }
  document.versions.push(text);
  document.live = text;
  const answer = routeAnswer(
    "POST /api/v1/issues/{key}/artifacts",
    { artifact: artifactOf(document), version: versionOf(document.versions.length) },
    201
  );
  afterUpload();
  return Response.json(answer, { status: 201 });
}

async function uploadOf(request: Request): Promise<Upload> {
  if (request.headers.get("content-type")?.startsWith("application/json") === true) {
    const { name, content, precondition } = await request.json();
    return { name, text: content, precondition };
  }
  const form = await request.formData();
  const field = form.get("precondition");
  return {
    name: String(form.get("name")),
    text: await (form.get("file") as File).text(),
    precondition: field === null ? undefined : JSON.parse(String(field)),
  };
}

async function answerDispatch(input: string | URL | Request, init?: RequestInit) {
  const request = new Request(input, init);
  const { pathname, searchParams } = new URL(request.url);
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  const route = `${request.method} ${pathname}`;
  switch (route) {
    case "POST /api/v1/markdown/round-trip":
    case "POST /api/v1/markdown/file-round-trip": {
      const body = await request.json();
      const markdown = body.markdown ?? Buffer.from(body.file, "base64").toString("utf8");
      return (
        (body.new_document === true ? newDocumentRefusal(markdown) : undefined) ??
        Response.json({ markdown })
      );
    }
    case "GET /api/v1/issues/DSP-1/artifacts":
      return Response.json(documents.map(artifactOf));
    case "GET /api/v2/projects/DSP/artifacts": {
      const reference = searchParams.get("reference");
      const items = documents
        .filter(({ name, slug }) => reference === name || reference === slug)
        .map((document) => {
          const { versions, ...row } = artifactOf(document);
          return { ...row, latest_version: versions.length, version_count: versions.length };
        });
      return Response.json({ items, limit: 100, offset: 0, total: items.length });
    }
    case "POST /api/v1/issues/DSP-1/artifacts":
    case "POST /api/v1/projects/DSP/artifacts":
      return store(await uploadOf(request));
  }
  const read = /^GET \/api\/v1\/artifacts\/([^/]+)\/text$/.exec(route);
  const document = documents.find(({ id }) => id === read?.[1]);
  if (document === undefined) return refusal(404, "NOT_FOUND", `no ${route}`);
  if (textReadsFail) return refusal(500, "INTERNAL", "the text could not be read");
  const matched = document.versions.lastIndexOf(document.live) + 1;
  return Response.json({
    markdown: document.live,
    token: tokenOf(document.live, document.comments),
    version: matched === 0 ? document.versions.length : matched,
    unsettled: matched === 0,
    delete_count: 0,
  });
}

const stubDispatch = keyedLayer(answerDispatch, {
  judged: (response) => response.status !== 404,
}) as typeof fetch;

const FIRST = "# Plan\n\nThe first text.\n";
const SECOND = "# Plan\n\nThe second text.\n";
const THEIRS = "# Plan\n\nThe text somebody else wrote.\n";

beforeEach(() => {
  documents = [
    {
      id: "doc-plan",
      name: "plan.md",
      slug: "plan-md",
      versions: [FIRST],
      live: FIRST,
      comments: 0,
    },
  ];
  uploads = [];
  stateDir = makeDirectory();
  afterUpload = () => {};
  textReadsFail = false;
  owner = "issue";
  resetAdviceMemory();
});

async function run(argv: readonly string[]): Promise<{ code: number; stdout: string }> {
  let stdout = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: "http://127.0.0.1:9",
      DISPATCH_TOKEN: CREDENTIAL,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: () => {},
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl: stubDispatch,
    }
  );
  return { code, stdout };
}

const SOURCES = [
  ["--content", (text: string) => ["--content", text]],
  [
    "--path",
    (text: string) => {
      const path = join(stateDir, "kept.md");
      writeFileSync(path, text);
      return ["--path", path];
    },
  ],
] as const;

const upload = (name: string, source: readonly string[], flags: readonly string[] = []) =>
  run([
    "artifact",
    ...(owner === "issue" ? ["--issue", "DSP-1"] : ["--project", "DSP"]),
    "--name",
    name,
    ...source,
    ...flags,
  ]);

const naming = (token: string) => ["--precondition-json", JSON.stringify({ document: token })];

const printedToken = (stdout: string) =>
  /^Document token: (sha256:[0-9a-f]{64})$/m.exec(stdout)?.[1];

const problemOf = (stdout: string) =>
  stdout.split("\n").find((line) => /^- (issue DSP-1|project DSP) /.test(line)) ?? "";

describe.each(SOURCES)("dispatch artifact saves a kept file whole, by %s", (_flag, sourceOf) => {
  test("a token without --force writes the next version", async () => {
    const saved = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));

    expect(saved.code, saved.stdout).toBe(0);
    expect(saved.stdout).toContain("Uploaded plan.md as version 2");
    expect(uploads).toEqual([
      { name: "plan.md", text: SECOND, precondition: { document: tokenOf(FIRST) } },
    ]);
    expect(documents.map(({ versions }) => versions)).toEqual([[FIRST, SECOND]]);
  });

  test("an old token is refused and writes nothing", async () => {
    documents[0]?.versions.push(THEIRS);
    if (documents[0] !== undefined) documents[0].live = THEIRS;

    const saved = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));

    expect(saved.code, saved.stdout).toBe(1);
    expect(saved.stdout).toContain("PRECONDITION_FAILED");
    expect(documents.map(({ versions }) => versions)).toEqual([[FIRST, THEIRS]]);
  });

  test("a token from before a comment is refused, and the token of a new read saves the same file", async () => {
    if (documents[0] !== undefined) documents[0].comments = 1;

    const refused = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));
    expect(refused.code, refused.stdout).toBe(1);
    expect(refused.stdout).toContain("PRECONDITION_FAILED");

    const saved = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST, 1)));
    expect(saved.code, saved.stdout).toBe(0);
    expect(documents.map(({ versions }) => versions)).toEqual([[FIRST, SECOND]]);
  });

  test("a renamed document is not made again under its old name, and is saved by its slug", async () => {
    if (documents[0] !== undefined) documents[0].name = "steps.md";

    const refused = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));
    expect(refused.code, refused.stdout).toBe(2);
    expect(problemOf(refused.stdout)).toContain("dispatch read --issue DSP-1");

    const saved = await upload("plan-md", sourceOf(SECOND), naming(tokenOf(FIRST)));
    expect(saved.code, saved.stdout).toBe(0);
    expect(documents.map(({ versions }) => versions)).toEqual([[FIRST, SECOND]]);
  });

  test("a project's document is saved with its token, and a name the project does not list is refused", async () => {
    owner = "project";

    const saved = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));
    expect(saved.code, saved.stdout).toBe(0);
    expect(documents.map(({ versions }) => versions)).toEqual([[FIRST, SECOND]]);

    const refused = await upload("plna.md", sourceOf(SECOND), naming(tokenOf(SECOND)));
    expect(refused.code, refused.stdout).toBe(2);
    expect(problemOf(refused.stdout)).toContain("project DSP lists no document");
    expect(uploads).toHaveLength(1);
  });

  test("with neither a token nor --force it is refused, and the refusal names the token, then dispatch doc-edit, and not --force", async () => {
    const refused = await upload("plan.md", sourceOf(SECOND));

    expect(refused.code, refused.stdout).toBe(2);
    expect(uploads).toEqual([]);
    const problem = problemOf(refused.stdout);
    const token = problem.indexOf('--precondition-json \'{"document":"sha256:…"}\'');
    expect(token).toBeGreaterThan(-1);
    expect(problem.lastIndexOf("dispatch doc-edit")).toBeGreaterThan(token);
    expect(problem).not.toContain("--force");
  });

  test("--force alone writes the next version and names no token", async () => {
    const saved = await upload("plan.md", sourceOf(SECOND), ["--force"]);

    expect(saved.code, saved.stdout).toBe(0);
    expect(uploads).toEqual([{ name: "plan.md", text: SECOND, precondition: undefined }]);
    expect(documents.map(({ versions }) => versions)).toEqual([[FIRST, SECOND]]);
  });

  test("the command has a text checked by the rules for a replacement where a token is given, and else by those for a new document", async () => {
    const source = sourceOf(TWO_BLOCKS_ONE_ID);
    for (const flags of [[], ["--dry-run"]]) {
      const refused = await upload("plan.md", source, flags);
      expect(refused.code, refused.stdout).not.toBe(0);
      expect(refused.stdout).toContain("two blocks have the id same");
    }
    expect(uploads).toEqual([]);

    const token = naming(tokenOf(FIRST));
    const rehearsed = await upload("plan.md", source, [...token, "--dry-run"]);
    expect(rehearsed.code, rehearsed.stdout).toBe(0);
    expect(uploads).toEqual([]);

    const saved = await upload("plan.md", source, token);
    expect(saved.code, saved.stdout).toBe(0);
    expect(documents.map(({ versions }) => versions)).toEqual([[FIRST, TWO_BLOCKS_ONE_ID]]);
  });

  test.each([[[]], [["--force"]]])(
    "a token with a name nobody holds is refused before the upload is sent, with flags %j",
    async (flags) => {
      const saved = await upload("plna.md", sourceOf(SECOND), [
        ...naming(tokenOf(FIRST)),
        ...flags,
      ]);

      expect(saved.code, saved.stdout).toBe(2);
      expect(problemOf(saved.stdout)).toContain(
        'issue DSP-1 lists no document, file or picture named "plna.md"'
      );
      expect(uploads).toEqual([]);
      expect(documents.map(({ name }) => name)).toEqual(["plan.md"]);
    }
  );

  test("the answer prints the token the next save of the file takes", async () => {
    const third = "# Plan\n\nThe third text.\n";
    const first = await upload("notes.md", sourceOf(FIRST));
    const second = await upload(
      "notes.md",
      sourceOf(SECOND),
      naming(printedToken(first.stdout) ?? "none printed")
    );
    const last = await upload(
      "notes.md",
      sourceOf(third),
      naming(printedToken(second.stdout) ?? "none printed")
    );

    expect(last.code, last.stdout).toBe(0);
    expect(documents.at(-1)?.versions).toEqual([FIRST, SECOND, third]);
  });

  test("the answer prints no token where somebody wrote after the upload", async () => {
    afterUpload = () => {
      if (documents[0] !== undefined) documents[0].live = THEIRS;
    };

    const saved = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));

    expect(saved.code, saved.stdout).toBe(0);
    expect(saved.stdout).toContain("Uploaded plan.md as version 2");
    expect(printedToken(saved.stdout)).toBeUndefined();
  });

  test("the answer prints no token where a later version stands", async () => {
    afterUpload = () => {
      documents[0]?.versions.push(THEIRS);
      if (documents[0] !== undefined) documents[0].live = THEIRS;
    };

    const saved = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));

    expect(saved.code, saved.stdout).toBe(0);
    expect(printedToken(saved.stdout)).toBeUndefined();
  });

  test("an upload that landed is reported as landed where its new token cannot be read", async () => {
    afterUpload = () => {
      textReadsFail = true;
    };

    const saved = await upload("plan.md", sourceOf(SECOND), naming(tokenOf(FIRST)));

    expect(saved.code, saved.stdout).toBe(0);
    expect(saved.stdout).toContain("Uploaded plan.md as version 2");
    expect(printedToken(saved.stdout)).toBeUndefined();
  });
});

test("a token with a name nobody holds and no text makes no empty document", async () => {
  const made = await upload("plna.md", [], naming(tokenOf(FIRST)));

  expect(made.code, made.stdout).toBe(2);
  expect(problemOf(made.stdout)).toContain(
    'issue DSP-1 lists no document, file or picture named "plna.md"'
  );
  expect(uploads).toEqual([]);
});
