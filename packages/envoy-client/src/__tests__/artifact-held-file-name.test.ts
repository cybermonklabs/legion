import { beforeEach, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("artifact-held-file-name");

const TOKEN = fixtureSecret("dsp");

type Kind = "doc" | "file" | "image";

interface StoredVersion {
  readonly number: number;
  readonly bytes: Uint8Array;
  readonly mime: string;
  readonly hashed: boolean;
}

interface StoredArtifact {
  readonly id: string;
  readonly name: string;
  readonly slug: string;
  readonly kind: Kind;
  readonly versions: StoredVersion[];
}

const PNG = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

const ascii = (text: string) => [...new TextEncoder().encode(text)];

const HEADS = {
  png: [...PNG],
  jpeg: [0xff, 0xd8, 0xff, 0xe0],
  gif: ascii("GIF89a"),
  webp: [...ascii("RIFF"), 0x24, 0x00, 0x00, 0x00, ...ascii("WEBPVP8 ")],
  riff: [...ascii("RIFF"), 0x24, 0x00, 0x00, 0x00, ...ascii("WEBP")],
} as const;

const bytesOf = (format: keyof typeof HEADS, text: string) =>
  new Uint8Array([...HEADS[format], ...ascii(text)]);
const pictureOf = (text: string) => bytesOf("png", text);
const textOf = (text: string) => new TextEncoder().encode(`${text}\n`);
const hexOf = (bytes: Uint8Array) => createHash("sha256").update(bytes).digest("hex");

let statesTokens = true;
let held: StoredArtifact[] = [];
const uploads: Array<{ readonly name: string; readonly precondition: unknown }> = [];
let stateDir = "";
let projectOwner = false;
let declaresReference = true;
let beforeListPage: (offset: number) => void;
const requests: string[] = [];

const versionOf = (artifact: StoredArtifact, version: StoredVersion) => ({
  number: version.number,
  named: false,
  summary: null,
  authors: [{ kind: "session", id: "ses-0" }],
  created_at: "2026-11-24T00:00:00Z",
  size: version.bytes.length,
  mime: version.mime,
  ...(artifact.kind !== "doc" && version.hashed ? { sha256: hexOf(version.bytes) } : {}),
  ...(artifact.kind !== "doc" && version.hashed && statesTokens
    ? { token: `sha256:${hexOf(version.bytes)}` }
    : {}),
});

const artifactOf = (artifact: StoredArtifact) => ({
  id: artifact.id,
  issue_key: projectOwner ? null : "DSP-1",
  project: "DSP",
  session_id: null,
  slug: artifact.slug,
  name: artifact.name,
  kind: artifact.kind,
  primary: false,
  created_by: { kind: "session", id: "ses-0" },
  created_at: "2026-11-24T00:00:00Z",
  versions: artifact.versions.map((version) => versionOf(artifact, version)),
});

function kindOf(mime: string, bytes: Uint8Array): Kind {
  if (mime.split(";")[0]?.trim() === "text/markdown") return "doc";
  const at = (offset: number, expected: readonly number[]) =>
    expected.every((byte, index) => bytes[offset + index] === byte);
  const picture =
    at(0, HEADS.png) ||
    at(0, [0xff, 0xd8, 0xff]) ||
    at(0, ascii("GIF87a")) ||
    at(0, ascii("GIF89a")) ||
    (at(0, ascii("RIFF")) && at(8, ascii("WEBPVP")));
  return picture ? "image" : "file";
}

const refusal = (status: number, code: string, error: string) =>
  Response.json({ code, error }, { status });

const UPLOAD = "POST /api/v2/issues/{key}/artifacts";

function uploadedOf(artifact: StoredArtifact) {
  const { versions: _versions, ...document } = artifactOf(artifact);
  return document;
}

const ROLE_SLUGS: readonly string[] = ["plan-md", "verification-md"];

function store(name: string, kind: Kind, bytes: Uint8Array, mime: string, precondition: unknown) {
  uploads.push({ name, precondition });
  const document = (precondition as { document?: string } | undefined)?.document;
  const target = held.find((artifact) => artifact.name === name || artifact.slug === name);
  if (target === undefined) {
    if (document !== undefined) {
      return refusal(409, "PRECONDITION_FAILED", `"${name}" has no token for an upload to name`);
    }
    const created: StoredArtifact = {
      id: `artifact-${held.length + 1}`,
      name,
      slug: name.replaceAll(".", "-"),
      kind,
      versions: [{ number: 1, bytes, mime, hashed: true }],
    };
    held.push(created);
    return Response.json(
      routeAnswer(
        UPLOAD,
        {
          artifact: uploadedOf(created),
          version: versionOf(created, created.versions[0] as StoredVersion),
        },
        201
      ),
      { status: 201 }
    );
  }
  if (target.kind !== kind) {
    if (kind === "doc" && ROLE_SLUGS.includes(target.slug)) {
      const standing = target.versions.at(-1);
      if (document !== undefined) {
        return refusal(409, "PRECONDITION_FAILED", `"${name}" has no token for an upload to name`);
      }
      const next: StoredVersion = {
        number: (standing?.number ?? 0) + 1,
        bytes,
        mime,
        hashed: true,
      };
      const converted: StoredArtifact = {
        ...target,
        kind: "doc",
        versions: [...target.versions, next],
      };
      held[held.indexOf(target)] = converted;
      return Response.json(
        routeAnswer(
          UPLOAD,
          { artifact: uploadedOf(converted), version: versionOf(converted, next) },
          201
        ),
        { status: 201 }
      );
    }
    return refusal(
      400,
      "ARTIFACT_KIND_MISMATCH",
      `"${name}" names a ${target.kind}; this upload is a ${kind}: give it another name`
    );
  }
  const standing = target.versions.at(-1);
  if (document !== undefined && target.kind !== "doc") {
    if (!statesTokens) {
      return refusal(
        400,
        "INVALID_PRECONDITION",
        "only a document has a version token; this upload is stored as a file"
      );
    }
    if (standing === undefined || !standing.hashed) {
      return refusal(409, "PRECONDITION_FAILED", `"${name}" has no token for an upload to name`);
    }
    if (document !== `sha256:${hexOf(standing.bytes)}`) {
      return refusal(
        409,
        "PRECONDITION_FAILED",
        `file upload precondition failed: "${name}" stands at another version`
      );
    }
  }
  const next: StoredVersion = { number: (standing?.number ?? 0) + 1, bytes, mime, hashed: true };
  target.versions.push(next);
  return Response.json(
    routeAnswer(UPLOAD, { artifact: uploadedOf(target), version: versionOf(target, next) }, 201),
    { status: 201 }
  );
}

const answerDispatch = async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  const url = new URL(request.url);
  const { pathname } = url;
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  requests.push(`${request.method} ${pathname}${url.search}`);
  if (request.method === "GET" && pathname === "/api/v2/projects/DSP/artifacts") {
    const reference = url.searchParams.get("reference");
    const offset = Number(url.searchParams.get("offset"));
    if (reference !== null && !declaresReference) {
      return Response.json(
        {
          code: "QUERY_KEY_UNKNOWN",
          error: 'this route does not declare the query key "reference"; it declares issue',
          key: "reference",
          declared: ["issue"],
        },
        { status: 400 }
      );
    }
    beforeListPage(offset);
    const matches = held.filter(
      (artifact) =>
        reference === null ||
        artifact.id === reference ||
        artifact.slug === reference ||
        artifact.name === reference
    );
    const limit = Number(url.searchParams.get("limit"));
    return Response.json({
      items: matches.slice(offset, offset + limit).map((artifact) => {
        const { versions, ...row } = artifactOf(artifact);
        return {
          ...row,
          latest_version: versions.at(-1)?.number ?? null,
          latest_version_at: versions.at(-1)?.created_at ?? null,
          latest_version_size: versions.at(-1)?.size ?? null,
          version_count: versions.length,
          unsettled: null,
        };
      }),
      limit,
      offset,
      total: matches.length,
    });
  }
  if (request.method === "GET" && pathname === "/api/v1/projects/DSP/artifacts") {
    return Response.json(held.map(artifactOf));
  }
  const detail = pathname.match(/^\/api\/v1\/artifacts\/([^/]+)$/);
  if (request.method === "GET" && detail?.[1] !== undefined) {
    const artifact = held.find((candidate) => candidate.id === detail[1]);
    return artifact === undefined
      ? refusal(404, "ARTIFACT_NOT_FOUND", "not found")
      : Response.json(artifactOf(artifact));
  }
  if (request.method === "POST" && pathname === "/api/v2/markdown-round-trips") {
    return Response.json({ markdown: (await request.json()).markdown });
  }
  if (request.method === "GET" && pathname.endsWith("/text")) {
    return Response.json({
      markdown: "# Plan\n",
      token: "sha256:live",
      version: 1,
      delete_count: 2,
    });
  }
  if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1/artifacts") {
    return Response.json(held.map(artifactOf));
  }
  if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
    return Response.json({
      key: "DSP-1",
      primary_artifact_id: null,
      artifacts: held.map(artifactOf),
      open_asks: [],
    });
  }
  const read = pathname.match(/^\/api\/v1\/artifacts\/([^/]+)\/versions\/(\d+)$/);
  if (request.method === "GET" && read !== null) {
    const version = held.find((artifact) => artifact.id === read[1])?.versions[Number(read[2]) - 1];
    if (version === undefined) return refusal(404, "NOT_FOUND", "no version");
    return new Response(new Uint8Array(version.bytes), {
      status: 200,
      headers: { "Content-Type": version.mime },
    });
  }
  if (
    request.method === "POST" &&
    (pathname === "/api/v2/issues/DSP-1/artifacts" || pathname === "/api/v2/projects/DSP/artifacts")
  ) {
    if (request.headers.get("content-type")?.startsWith("application/json") === true) {
      const body = (await request.json()) as {
        name: string;
        content: string;
        precondition?: unknown;
      };
      return store(body.name, "doc", textOf(body.content), "text/markdown", body.precondition);
    }
    const raw = await request.clone().text();
    const declared =
      raw.match(/name="file"; filename="[^"]*"\r\nContent-Type: ([^\r\n]+)/)?.[1] ??
      "application/octet-stream";
    const form = await request.formData();
    const file = form.get("file") as File;
    const bytes = new Uint8Array(await file.arrayBuffer());
    const field = form.get("precondition");
    return store(
      String(form.get("name")),
      kindOf(declared, bytes),
      bytes,
      declared,
      field === null ? undefined : JSON.parse(String(field))
    );
  }
  return refusal(404, "NOT_FOUND", "not found");
};

const stubDispatch = keyedLayer(answerDispatch, {
  judged: (response) => response.status !== 404,
}) as typeof fetch;

beforeEach(() => {
  statesTokens = true;
  projectOwner = false;
  declaresReference = true;
  beforeListPage = () => {};
  requests.length = 0;
  held = [
    {
      id: "doc-1",
      name: "plan.md",
      slug: "plan-md",
      kind: "doc",
      versions: [{ number: 1, bytes: textOf("# Plan"), mime: "text/markdown", hashed: false }],
    },
    {
      id: "file-1",
      name: "notes",
      slug: "notes",
      kind: "file",
      versions: [{ number: 1, bytes: textOf("first"), mime: "text/plain", hashed: true }],
    },
    {
      id: "image-1",
      name: "chart",
      slug: "chart",
      kind: "image",
      versions: [{ number: 1, bytes: pictureOf("first"), mime: "image/png", hashed: true }],
    },
  ];
  uploads.length = 0;
  stateDir = makeDirectory();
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
      DISPATCH_TOKEN: TOKEN,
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

function pathOf(file: string, bytes: Uint8Array): string {
  const path = join(stateDir, file);
  writeFileSync(path, bytes);
  return path;
}

function upload(name: string, source: readonly string[], flags: readonly string[] = []) {
  return run(["artifact", "--issue", "DSP-1", "--name", name, ...source, ...flags]);
}

function refusalOf(stdout: string, name: string): string {
  const line = stdout
    .split("\n")
    .find((text) => text.startsWith(`- issue DSP-1 already holds ${name} `));
  expect(line, stdout).toBeDefined();
  return line ?? "";
}

async function readToken(slug: string): Promise<string> {
  const read = await run(["doc-read", "--issue", "DSP-1", "--artifact", slug]);
  expect(read.code, read.stdout).toBe(0);
  const token = read.stdout.split("\n")[1]?.match(/^Document token: (sha256:[0-9a-f]{64})$/)?.[1];
  expect(token, read.stdout).toBeDefined();
  return token ?? "";
}

function advisedFlags(text: string, ownToken: string | undefined): string[] {
  const flags = [
    ...(text.includes("--force") ? ["--force"] : []),
    ...(text.includes("--precondition-json")
      ? ["--precondition-json", JSON.stringify({ document: ownToken })]
      : []),
  ];
  expect(flags, text).not.toEqual([]);
  return flags;
}

describe("dispatch artifact under a name the owner holds", () => {
  test.each([
    ["a document", "plan.md", ["--content", "# Plan\n"]],
    ["a file", "notes", ["--path", "notes.txt"]],
  ] as const)(
    "a project upload under %s's name refuses detail once and preserves --force",
    async (_kind, name, source) => {
      projectOwner = true;
      if (source[0] === "--path") pathOf("notes.txt", textOf("second"));
      const refused = await run(["artifact", "--project", "DSP", "--name", name, ...source]);
      expect(refused.code, refused.stdout).toBe(2);
      expect(refused.stdout).toContain(`project DSP already holds ${name}`);
      expect(
        requests.filter((request) => /^GET \/api\/v1\/artifacts\/[^/]+$/.test(request))
      ).toHaveLength(1);
      requests.length = 0;
      const forced = await run([
        "artifact",
        "--project",
        "DSP",
        "--name",
        name,
        ...source,
        "--force",
      ]);
      expect(forced.code, forced.stdout).toBe(0);
      expect(forced.stdout).toContain("as version 2");
      expect(
        requests.filter((request) => /^GET \/api\/v1\/artifacts\/[^/]+$/.test(request))
      ).toEqual([]);
    }
  );

  test("a project upload reads all normalized-name matches before preferring a held slug", async () => {
    projectOwner = true;
    held = [
      ...Array.from({ length: 200 }, (_, index) => ({
        id: `named-${index}`,
        name: "shared",
        slug: `shared-${index}`,
        kind: "file" as const,
        versions: [{ number: 1, bytes: textOf("first"), mime: "text/plain", hashed: true }],
      })),
      {
        id: "slug-holder",
        name: "Held slug",
        slug: "shared",
        kind: "file",
        versions: [{ number: 1, bytes: textOf("first"), mime: "text/plain", hashed: true }],
      },
    ];
    const refused = await run([
      "artifact",
      "--project",
      "DSP",
      "--name",
      " shared ",
      "--path",
      pathOf("shared.txt", textOf("second")),
    ]);
    expect(refused.code, refused.stdout).toBe(2);
    expect(refused.stdout).toContain(
      "project DSP already holds Held slug (slug shared, kind file)"
    );
    expect(requests).toEqual([
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=shared&limit=200&offset=0",
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=shared&limit=200&offset=199",
      "GET /api/v1/artifacts/slug-holder",
    ]);
  });

  test("a project upload on a server without reference= checks the name in one v1 list", async () => {
    projectOwner = true;
    declaresReference = false;
    const refused = await run([
      "artifact",
      "--project",
      "DSP",
      "--name",
      "notes",
      "--path",
      pathOf("notes.txt", textOf("second")),
    ]);
    expect(refused.code, refused.stdout).toBe(2);
    expect(refused.stdout).toContain("project DSP already holds notes");
    expect(requests).toEqual([
      "GET /api/v2/projects/DSP/artifacts?issue=none&reference=notes&limit=200&offset=0",
      "GET /api/v1/projects/DSP/artifacts?unlinked=true",
    ]);
  });

  test("a project upload sends nothing when the list of its name's holders never stands still", async () => {
    projectOwner = true;
    held = Array.from({ length: 210 }, (_, index) => ({
      id: `doc-${index + 1}`,
      name: "held.md",
      slug: `held-${index + 1}-md`,
      kind: "doc" as const,
      versions: [{ number: 1, bytes: textOf("# Held"), mime: "text/markdown", hashed: false }],
    }));
    beforeListPage = (offset) => {
      if (offset > 0) held.shift();
    };
    const failed = await run([
      "artifact",
      "--project",
      "DSP",
      "--name",
      "held.md",
      "--content",
      "# Mine\n",
    ]);
    expect(failed.code).not.toBe(0);
    expect(failed.stdout).toContain("documents changed during each of 3 readings");
    expect(uploads).toEqual([]);
  });

  test.each([false, true])("a new project name uploads with force=%s", async (force) => {
    projectOwner = true;
    const result = await run([
      "artifact",
      "--project",
      "DSP",
      "--name",
      "new.md",
      "--content",
      "# New\n",
      ...(force ? ["--force"] : []),
    ]);
    expect(result.code, result.stdout).toBe(0);
    expect(result.stdout).toContain("Uploaded new.md as version 1");
    expect(held.find((artifact) => artifact.name === "new.md")?.versions).toHaveLength(1);
    expect(requests.some((request) => /^GET \/api\/v1\/artifacts\/[^/]+$/.test(request))).toBe(
      false
    );
  });

  test.each([
    ["a file", "notes", "notes.txt", textOf],
    ["a picture", "chart", "chart.png", pictureOf],
  ] as const)(
    "for %s, prints no token, and a stale reader following it cannot overwrite the newer version",
    async (_label, name, file, contentOf) => {
      const v1Token = await readToken(name);
      const written = await upload(
        name,
        ["--path", pathOf(`b-${file}`, contentOf("from B"))],
        ["--force"]
      );
      expect(written.code, written.stdout).toBe(0);
      const standing = held.find((artifact) => artifact.name === name)?.versions.at(-1);

      const refused = await upload(name, ["--path", pathOf(`a-${file}`, contentOf("from A"))]);
      expect(refused.code, refused.stdout).toBe(2);
      const text = refusalOf(refused.stdout, name);
      expect(text).not.toContain("sha256:");
      expect(text).toContain("dispatch doc-read");
      expect(text).toContain("--precondition-json");
      expect(text).not.toContain("--force");

      const stale = await upload(
        name,
        ["--path", pathOf(`a-${file}`, contentOf("from A"))],
        advisedFlags(text, v1Token)
      );
      expect(stale.code, stale.stdout).toBe(1);
      expect(stale.stdout).toContain("PRECONDITION_FAILED");
      expect(held.find((artifact) => artifact.name === name)?.versions.at(-1)).toBe(standing);

      const fresh = await upload(
        name,
        ["--path", pathOf(`a-${file}`, contentOf("from A"))],
        advisedFlags(text, await readToken(name))
      );
      expect(fresh.code, fresh.stdout).toBe(0);
      expect(held.find((artifact) => artifact.name === name)?.versions).toHaveLength(3);
    }
  );

  // If this test fails because it is brittle, delete it.
  test.each([
    [
      "a Dispatch that states no file token",
      () => {
        statesTokens = false;
      },
    ],
    [
      "a version stored with no hash",
      () => {
        const notes = held.find((artifact) => artifact.name === "notes");
        if (notes !== undefined)
          notes.versions[0] = { ...(notes.versions[0] as StoredVersion), hashed: false };
      },
    ],
  ] as const)(
    "advises --force alone for %s, and the upload sending exactly that is taken",
    async (_label, arrange) => {
      arrange();
      const refused = await upload("notes", ["--path", pathOf("n.txt", textOf("second"))]);
      expect(refused.code, refused.stdout).toBe(2);
      const text = refusalOf(refused.stdout, "notes");
      expect(text).toContain("--force");
      expect(text).not.toContain("--precondition-json");

      const taken = await upload(
        "notes",
        ["--path", pathOf("n.txt", textOf("second"))],
        advisedFlags(text, undefined)
      );
      expect(taken.code, taken.stdout).toBe(0);
      expect(uploads).toEqual([{ name: "notes", precondition: undefined }]);
    }
  );

  // If this test fails because it is brittle, delete it.
  test.each([
    ["a --content document over a file", "notes", ["--content", "# Notes\n"]],
    ["a --content document over a picture", "chart", ["--content", "# Chart\n"]],
    ["PNG bytes over a file", "notes", ["--path", "png"]],
    ["WebP bytes over a file", "notes", ["--path", "webp"]],
    ["JPEG bytes over a file", "notes", ["--path", "jpeg"]],
    ["GIF bytes over a file", "notes", ["--path", "gif"]],
    ["text bytes over a picture", "chart", ["--path", "text"]],
    ["a RIFF that holds no WebP chunk over a picture", "chart", ["--path", "riff"]],
    ["a file over a document", "plan-md", ["--path", "text"]],
    ["PNG bytes over a document", "plan-md", ["--path", "png"]],
  ] as const)("refuses %s naming another name and no flag", async (_label, name, given) => {
    const source =
      given[0] === "--path"
        ? [
            "--path",
            pathOf(
              `other.${given[1]}`,
              given[1] === "text" ? textOf("other") : bytesOf(given[1], "other")
            ),
          ]
        : [...given];
    const refused = await upload(name, source);
    expect(refused.code, refused.stdout).toBe(2);
    const text = refusalOf(refused.stdout, name === "plan-md" ? "plan.md" : name);
    expect(text).toMatch(/\b(?:another|different|new) name\b/i);
    expect(text).not.toContain("--force");
    expect(text).not.toContain("--precondition-json");
    expect(uploads).toEqual([]);

    const forced = await upload(name, source, ["--force"]);
    expect(forced.code, forced.stdout).toBe(1);
    expect(forced.stdout).toContain("ARTIFACT_KIND_MISMATCH");

    const renamed = await upload(`${name.replace(".md", "")}-other`, source);
    expect(renamed.code, renamed.stdout).toBe(0);
  });

  test.each([
    ["WebP bytes over a picture", "chart", "webp"],
    ["JPEG bytes over a picture", "chart", "jpeg"],
    ["GIF bytes over a picture", "chart", "gif"],
    ["a RIFF that holds no WebP chunk over a file", "notes", "riff"],
  ] as const)("advises the replacement for %s, and it is taken", async (_label, name, format) => {
    const source = ["--path", pathOf(`next.${format}`, bytesOf(format, "next"))];
    const refused = await upload(name, source);
    expect(refused.code, refused.stdout).toBe(2);
    const text = refusalOf(refused.stdout, name);
    expect(text).not.toContain("another name");
    expect(text).toContain("--precondition-json");

    const taken = await upload(name, source, advisedFlags(text, await readToken(name)));
    expect(taken.code, taken.stdout).toBe(0);
    expect(taken.stdout).toContain("as version 2");
  });

  test("the answer to a file's upload prints the token its next save takes", async () => {
    const save = async (text: string, flags: readonly string[]) => {
      const saved = await upload("log", ["--path", pathOf("log.txt", textOf(text))], flags);
      expect(saved.code, saved.stdout).toBe(0);
      const token = /^Document token: (sha256:[0-9a-f]{64})$/m.exec(saved.stdout)?.[1];
      return ["--precondition-json", JSON.stringify({ document: token })];
    };

    await save("third", await save("second", await save("first", [])));

    expect(held.find((artifact) => artifact.name === "log")?.versions).toHaveLength(3);
  });

  test("does not name dispatch doc-edit for a file", async () => {
    const refused = await upload("notes", ["--path", pathOf("n.txt", textOf("second"))]);
    expect(refusalOf(refused.stdout, "notes")).not.toContain("doc-edit");
  });
});

describe("dispatch artifact over a role document Dispatch holds as a file", () => {
  test.each([
    ["--content", (text: string) => ["--content", text]],
    ["a Markdown --path", (text: string) => ["--path", pathOf("plan.md", textOf(text))]],
  ] as const)(
    "a Markdown upload under plan.md over a held file, by %s, is sent to no other name and is taken",
    async (_label, sourceOf) => {
      held[0] = {
        id: "file-plan",
        name: "plan.md",
        slug: "plan-md",
        kind: "file",
        versions: [
          {
            number: 1,
            bytes: textOf("The plan, stored as a file.\n"),
            mime: "text/plain",
            hashed: true,
          },
        ],
      };
      const source = sourceOf(":::plan_task{#t1}\nShip the parser.\n:::\n");
      let answer = await upload("plan.md", source);
      if (answer.code !== 0) {
        expect(answer.code, answer.stdout).toBe(2);
        const text = refusalOf(answer.stdout, "plan.md");
        expect(text).not.toContain("another name");
        expect(text).not.toContain("with force or without");
        expect(text).toContain("--force");
        const flags = text.includes("--precondition-json")
          ? [
              "--force",
              "--precondition-json",
              JSON.stringify({ document: await readToken("plan-md") }),
            ]
          : ["--force"];
        answer = await upload("plan.md", source, flags);
      }
      expect(answer.code, answer.stdout).toBe(0);
      const plan = held.find((artifact) => artifact.slug === "plan-md");
      expect(plan?.kind).toBe("doc");
      expect(plan?.versions).toHaveLength(2);
    }
  );

  test.each([[[]], [["--force"]]])(
    "a token on that upload, with flags %j, is refused before it is sent, and --force alone is taken",
    async (flags) => {
      const bytes = textOf("The plan, stored as a file.");
      held[0] = {
        id: "file-plan",
        name: "plan.md",
        slug: "plan-md",
        kind: "file",
        versions: [{ number: 1, bytes, mime: "text/plain", hashed: true }],
      };
      const source = ["--content", "# Plan\n"];
      const token = JSON.stringify({ document: await readToken("plan-md") });

      const refused = await upload("plan.md", source, ["--precondition-json", token, ...flags]);

      expect(refused.code, refused.stdout).toBe(2);
      expect(uploads).toEqual([]);
      const advised = advisedFlags(refusalOf(refused.stdout, "plan.md"), undefined);
      expect(advised).toEqual(["--force"]);
      const taken = await upload("plan.md", source, advised);
      expect(taken.code, taken.stdout).toBe(0);
      expect(held.find((artifact) => artifact.slug === "plan-md")?.kind).toBe("doc");
    }
  );
});
