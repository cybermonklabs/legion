import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import {
  ARTIFACT_ID,
  AT,
  artifactBody,
  ISSUE,
  issueBody,
  OTHER_UUID,
  UUID,
  versionBody,
} from "./dispatch-command-surface-responses";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";
import { projectDocumentPage } from "./dispatch-document-request";

const makeDirectory = temporaryDirectories("dispatch-document-upload-selection");
const PROJECT = "DSP";
const CONTENT = "# Replacement\n";
const TOKEN = `sha256:${"c".repeat(64)}`;
const target = { id: UUID, slug: "decision-md", name: "Decision.md", deleteCount: 3 };
const namesake = { id: OTHER_UUID, slug: "old-draft", name: UUID, deleteCount: 9 };

interface Row {
  readonly id: string;
  readonly slug: string;
  readonly name: string;
  readonly deleteCount: number;
  readonly owner?: string;
  readonly kind?: "doc" | "file";
  readonly state?: "marked" | "retired";
  readonly primary?: boolean;
}

function fixture(rows: readonly Row[], owner = ISSUE) {
  const cwd = makeDirectory();
  const textReads: string[] = [];
  const uploads: {
    readonly name: string;
    readonly id: string | undefined;
    readonly deleteCount: number | undefined;
    readonly mime: string;
    readonly precondition: unknown;
  }[] = [];
  const ownerPath = owner === PROJECT ? `/api/v1/projects/${owner}` : `/api/v1/issues/${owner}`;
  const owned = rows.filter((row) => (row.owner ?? owner) === owner);
  const ownerFlags = owner === PROJECT ? ["--project", PROJECT] : ["--issue", owner];
  const body = (row: Row) => ({
    ...artifactBody(row.name, row.kind),
    id: row.id,
    slug: row.slug,
    primary: row.primary ?? false,
    issue_key: (row.owner ?? owner) === PROJECT ? null : (row.owner ?? owner),
    ref_key: `${row.owner ?? owner}/${row.slug}`,
    ...(row.state === "marked"
      ? { deleted_at: AT, deleted_by: { kind: "session", id: "ses-1" } }
      : {}),
  });
  const refusal = (status: number, code: string) =>
    Response.json({ code, error: code }, { status });
  const missing = () => refusal(404, "ARTIFACT_NOT_FOUND");
  const deleted = () => refusal(410, "ARTIFACT_DELETED");
  const metadata = (row: Row | undefined) => {
    if (row === undefined) return missing();
    if (row.state === "marked") return deleted();
    const response = Response.json(body(row));
    if (row.state === "retired") {
      response.headers.set(DISPATCH_DOCUMENT_RETIRED_HEADER, DISPATCH_DOCUMENT_RETIRED_VALUE);
    }
    return response;
  };
  // Unlike the metadata route, upload SQL includes retired titles and only accepts names or slugs.
  const byUploadName = (name: string) =>
    owned.find((row) => row.slug === name) ?? owned.find((row) => row.name === name);
  const answerDispatch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = new Request(input, init);
    const url = new URL(request.url);
    const path = decodeURIComponent(url.pathname);
    if (asksWhoami(path)) return Response.json(WHOAMI_NO_CUT);
    if (request.method === "GET") {
      if (path === ownerPath) {
        return Response.json({
          ...issueBody(owner),
          primary_artifact_id: owned.find((row) => row.primary === true)?.id ?? null,
          artifacts: owned.filter((row) => row.state === undefined).map(body),
        });
      }
      if (path === `/api/v2/projects/${PROJECT}/artifacts`) {
        return projectDocumentPage(
          url,
          rows
            .filter((row) => (row.owner ?? owner) === PROJECT && row.state !== "retired")
            .map(body)
        );
      }
      if (path === `${ownerPath}/artifacts`) {
        const marked = url.searchParams.get("include_deleted") === "true";
        return Response.json(
          owned
            .filter((row) => row.state === undefined || (marked && row.state === "marked"))
            .map(body)
        );
      }
      if (path.startsWith(`${ownerPath}/artifacts/`)) {
        const reference = path.slice(`${ownerPath}/artifacts/`.length);
        return metadata(
          owned.find((row) => row.slug === reference) ??
            owned.find(
              (row) => row.name === reference && row.state !== "retired" && row.kind !== "file"
            )
        );
      }
      const id = /^\/api\/v1\/artifacts\/([^/]+)(\/text)?$/.exec(path);
      if (id !== null) {
        const row = rows.find((row) => row.id === id[1]);
        if (id[2] === undefined) return metadata(row);
        textReads.push(id[1] ?? "");
        if (row === undefined) return missing();
        if (row.state === "marked") return deleted();
        return Response.json({
          markdown: "# Existing\n",
          token: TOKEN,
          version: 1,
          delete_count: row.deleteCount,
        });
      }
    }
    if (request.method === "POST" && path === "/api/v1/markdown/round-trip") {
      const { markdown } = (await request.json()) as { readonly markdown: string };
      return Response.json({ markdown });
    }
    if (request.method === "POST" && path === "/api/v1/markdown/file-round-trip") {
      const { file } = (await request.json()) as { readonly file: string };
      return Response.json({ markdown: Buffer.from(file, "base64").toString("utf8") });
    }
    if (request.method === "POST" && path === `${ownerPath}/artifacts`) {
      let rawName: string;
      let deleteCount: number | undefined;
      let precondition: unknown;
      let mime = "text/markdown";
      if (request.headers.get("content-type")?.startsWith("multipart/form-data")) {
        const wire = await request.clone().text();
        mime =
          wire.match(
            /Content-Disposition: form-data; name="file";[^\r\n]*\r\nContent-Type: ([^\r\n]*)/i
          )?.[1] ?? "";
        const form = await request.formData();
        const file = form.get("file");
        if (!(file instanceof File)) throw new Error("Artifact upload did not send its file.");
        rawName = String(form.get("name"));
        const count = form.get("delete_count");
        deleteCount = count === null ? undefined : Number(count);
        const base = form.get("precondition");
        precondition = base === null ? undefined : JSON.parse(String(base));
      } else {
        const input = (await request.json()) as {
          readonly name: string;
          readonly delete_count?: number;
          readonly precondition?: unknown;
        };
        rawName = input.name;
        deleteCount = input.delete_count;
        precondition = input.precondition;
      }
      const name = rawName.trim();
      const row = byUploadName(name);
      uploads.push({ name: rawName, id: row?.id, deleteCount, mime, precondition });
      if (row?.state === "marked") return deleted();
      if (row?.state === "retired") return refusal(409, "DOCUMENT_RETIRED");
      const kind = mime.startsWith("text/markdown") ? "doc" : "file";
      if (row !== undefined && (row.kind ?? "doc") !== kind) {
        return refusal(400, "ARTIFACT_KIND_MISMATCH");
      }
      return Response.json(
        {
          artifact: body(
            row ?? { id: ARTIFACT_ID, slug: "new-artifact", name, deleteCount: 0, kind }
          ),
          version: { ...versionBody(), number: row === undefined ? 1 : 2 },
        },
        { status: 201 }
      );
    }
    return missing();
  };
  const fetchImpl = keyedLayer(answerDispatch, {
    judged: (response) => response.status !== 404,
  }) as typeof fetch;

  async function upload(
    name: string,
    flags: readonly string[] = [],
    source: readonly string[] = ["--content", CONTENT],
    force = true
  ) {
    let output = "";
    const append = (text: string) => {
      output += text;
    };
    const code = await runDispatchCli(
      [
        "artifact",
        ...ownerFlags,
        "--name",
        name,
        ...(force ? ["--force"] : []),
        ...source,
        ...flags,
      ],
      {
        HOME: cwd,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "ses-1",
        DISPATCH_URL: "http://127.0.0.1:9",
        DISPATCH_TOKEN: fixtureSecret("dsp"),
        DISPATCH_STATE_DIR: cwd,
      },
      {
        cwd,
        stdout: append,
        stderr: append,
        fetchImpl,
        readText: (path) => readFileSync(path, "utf8"),
      }
    );
    return { code, output };
  }
  function localFile(name: string) {
    const path = join(cwd, name);
    writeFileSync(path, CONTENT);
    return path;
  }
  return { upload, localFile, textReads, uploads };
}

test.each([ISSUE, PROJECT])(
  "forced upload by ID updates only the ID's document on %s",
  async (owner) => {
    const subject = fixture(
      [
        target,
        namesake,
        { ...namesake, id: ARTIFACT_ID, slug: "another-draft", name: target.slug },
      ],
      owner
    );
    const result = await subject.upload(UUID, [
      "--precondition-json",
      JSON.stringify({ document: TOKEN }),
    ]);
    expect(subject.textReads).toEqual([UUID]);
    expect(subject.uploads).toEqual([
      {
        name: "decision-md",
        id: UUID,
        deleteCount: 3,
        mime: "text/markdown",
        precondition: { document: TOKEN },
      },
    ]);
    expect(result.code, result.output).toBe(0);
  }
);

test("an explicit delete count bypasses the payload read but not ID selection", async () => {
  const subject = fixture([{ ...target, deleteCount: 0 }, namesake]);
  const result = await subject.upload(UUID, ["--delete-count", "0"]);
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads).toEqual([
    {
      name: "decision-md",
      id: UUID,
      deleteCount: 0,
      mime: "text/markdown",
      precondition: undefined,
    },
  ]);
  expect(result.code, result.output).toBe(0);
});

test("a new upload without force uses a UUID-shaped filename literally", async () => {
  const subject = fixture([target]);
  const result = await subject.upload(UUID, [], ["--content", CONTENT], false);
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads).toEqual([
    expect.objectContaining({ name: UUID, id: undefined, deleteCount: undefined }),
  ]);
  expect(result.code, result.output).toBe(0);
});

test("an exact ID with a Markdown path keeps its multipart file kind", async () => {
  const subject = fixture([target, namesake]);
  const result = await subject.upload(UUID, [], ["--path", subject.localFile("revision.md")]);
  expect(subject.textReads).toEqual([UUID]);
  expect(subject.uploads).toEqual([
    {
      name: "decision-md",
      id: UUID,
      deleteCount: 3,
      mime: "text/markdown",
      precondition: undefined,
    },
  ]);
  expect(result.code, result.output).toBe(0);
});

test.each([
  ["a missing ID that is also another document's title", [namesake], UUID, [UUID, "not found"]],
  ["an ID that does not exist", [], UUID, [UUID, "not found"]],
  [
    "an ID owned by another issue",
    [{ ...target, owner: "DSP-2" }, namesake],
    UUID,
    [UUID, "not found"],
  ],
  ["a marked ID", [{ ...target, state: "marked" }, namesake], UUID, ["ARTIFACT_DELETED"]],
  ["a marked title", [{ ...target, state: "marked" }], target.name, ["ARTIFACT_DELETED"]],
  ["a retired ID", [{ ...target, state: "retired" }, namesake], UUID, [UUID, "Dispatch retired"]],
  ["a retired slug", [{ ...target, state: "retired" }], target.slug, [UUID, "Dispatch retired"]],
  [
    "a retired slug that collides with a live title",
    [
      { ...target, state: "retired" },
      { ...namesake, name: target.slug },
    ],
    target.slug,
    [
      UUID,
      OTHER_UUID,
      `dispatch://${ISSUE}/artifact/${target.slug}`,
      `dispatch://${ISSUE}/artifact/${namesake.slug}`,
    ],
  ],
  [
    "a slug that collides with another live title",
    [target, { ...namesake, name: target.slug }],
    target.slug,
    [
      UUID,
      OTHER_UUID,
      `dispatch://${ISSUE}/artifact/${target.slug}`,
      `dispatch://${ISSUE}/artifact/${namesake.slug}`,
    ],
  ],
] as const)(
  "forced document upload refuses %s without reading text or uploading",
  async (_label, rows, name, refusal) => {
    const subject = fixture(rows);
    const result = await subject.upload(name);
    expect(subject.textReads).toEqual([]);
    expect(subject.uploads).toEqual([]);
    expect(result.code, result.output).not.toBe(0);
    for (const detail of refusal) expect(result.output).toContain(detail);
  }
);

test("a new upload under the name of a marked document sends no upload", async () => {
  const subject = fixture([{ ...target, state: "marked" }]);
  const result = await subject.upload(target.name, [], ["--content", CONTENT], false);
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads).toEqual([]);
  expect(result.code, result.output).not.toBe(0);
  expect(result.output).toContain("ARTIFACT_DELETED");
});

test("an ambiguous new-upload name explains how to select a replacement safely", async () => {
  const subject = fixture([target, { ...namesake, name: target.slug }]);
  const result = await subject.upload(target.slug, [], ["--content", CONTENT], false);
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads).toEqual([]);
  expect(result.output).toContain("--force");
  expect(result.output).toContain("choose a different filename");
  expect(result.output).toContain(`dispatch://${ISSUE}/artifact/${target.slug}`);
  expect(result.output).toContain(`dispatch://${ISSUE}/artifact/${namesake.slug}`);
});

test("the server refuses a retired title its metadata route cannot find", async () => {
  const subject = fixture([{ ...target, state: "retired" }]);
  const result = await subject.upload(target.name);
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads.map(({ id }) => id)).toEqual([UUID]);
  expect(result.code, result.output).not.toBe(0);
  expect(result.output).toContain("DOCUMENT_RETIRED");
});

test("a new literal name does not alias the issue's primary document", async () => {
  const subject = fixture([{ ...target, primary: true }]);
  const result = await subject.upload("spec");
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads).toEqual([
    {
      name: "spec",
      id: undefined,
      deleteCount: undefined,
      mime: "text/markdown",
      precondition: undefined,
    },
  ]);
  expect(result.code, result.output).toBe(0);
});

test("a forced ordinary file upload keeps its artifact and file kind", async () => {
  const subject = fixture([{ ...target, kind: "file", name: "Decision.txt" }]);
  const result = await subject.upload(
    "Decision.txt",
    [],
    ["--path", subject.localFile("revision.txt")]
  );
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads).toEqual([
    expect.objectContaining({
      id: UUID,
      deleteCount: undefined,
      mime: "text/plain;charset=utf-8",
    }),
  ]);
  expect(result.code, result.output).toBe(0);
});

test("a non-Markdown path cannot turn an ID-selected document into a file", async () => {
  const subject = fixture([target, { ...namesake, kind: "file" }]);
  const result = await subject.upload(UUID, [], ["--path", subject.localFile("revision.txt")]);
  expect(subject.textReads).toEqual([]);
  expect(subject.uploads).toEqual([
    expect.objectContaining({ id: UUID, mime: "text/plain;charset=utf-8" }),
  ]);
  expect(result.code, result.output).not.toBe(0);
  expect(result.output).toContain("ARTIFACT_KIND_MISMATCH");
});
