import { beforeEach, describe, expect, test } from "bun:test";
import { truncateSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { artifactListAnswer, listsArtifacts } from "../../test/artifact-list";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { PICTURE_UPLOAD_MAX_BYTES } from "../dispatch-pictures";

const makeDirectory = temporaryDirectories("artifact-upload-cap");

const TOKEN = fixtureSecret("dsp");

const CAP = PICTURE_UPLOAD_MAX_BYTES + 1024 * 1024;

const TOO_LARGE =
  "file too large: this Dispatch stores at most 26 MiB; put a larger file at " +
  "https://files.internal.example/large and link it";

const SCHEMA = "/api/v2/schema";
const LIST = "/api/v2/artifacts";
const UPLOADS = "/api/v2/issues/DSP-1/artifacts";

const UPLOAD = "POST /api/v2/issues/{key}/artifacts";

const answerOfCap = (cap: number) => () =>
  Response.json(
    routeAnswer("GET /api/v2/schema", {
      limits: { file_bytes: cap, file_too_large: TOO_LARGE },
    })
  );

const GZIP_HEAD = new Uint8Array([0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x03]);

let schema: () => Response;
let upload: () => Response;
const requests: string[] = [];
let stateDir = "";

const stored = () =>
  Response.json(
    routeAnswer(
      UPLOAD,
      {
        artifact: {
          id: "file-1",
          issue_key: "DSP-1",
          slug: "logs-tar-gz",
          name: "logs.tar.gz",
          kind: "file",
        },
        version: { number: 1 },
      },
      201
    ),
    { status: 201 }
  );

const stubDispatch = keyedLayer(
  async (input: RequestInfo | URL, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const url = new URL(String(input));
    const { pathname } = url;
    requests.push(`${method} ${pathname}`);
    if (method === "GET" && pathname === SCHEMA) return schema();
    if (method === "GET" && listsArtifacts(url)) return artifactListAnswer(url, []);
    if (method === "POST" && pathname === UPLOADS) return upload();
    return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
  },
  { judged: (response) => response.status !== 404 }
) as typeof fetch;

beforeEach(() => {
  schema = answerOfCap(CAP);
  upload = stored;
  requests.length = 0;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

function sparseArchive(size: number): string {
  const path = join(stateDir, "logs.tar.gz");
  writeFileSync(path, GZIP_HEAD);
  truncateSync(path, size);
  return path;
}

async function uploadOf(
  path: string,
  flags: readonly string[] = []
): Promise<{ code: number; stdout: string }> {
  let stdout = "";
  const code = await runDispatchCli(
    ["artifact", "--issue", "DSP-1", "--name", "logs.tar.gz", "--path", path, ...flags],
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
      readText: () => "",
      cwd: stateDir,
      fetchImpl: stubDispatch,
    }
  );
  return { code, stdout };
}

describe("dispatch artifact --path of a file past the most one upload carries", () => {
  test("refuses a file one byte past the cap the server's limits name in the server's words, as the server's upload refuses it, and sends no upload", async () => {
    const path = sparseArchive(CAP + 1);
    schema = () =>
      Response.json({ code: "NO_ROUTE", error: `no route for GET ${SCHEMA}` }, { status: 404 });
    upload = () => Response.json({ code: "CAP_EXCEEDED", error: TOO_LARGE }, { status: 413 });
    const refusedByUpload = await uploadOf(path);
    expect(requests).toEqual([`GET ${SCHEMA}`, `GET ${LIST}`, `POST ${UPLOADS}`]);

    requests.length = 0;
    schema = answerOfCap(CAP);
    upload = stored;
    const refused = await uploadOf(path);
    expect(refused).toEqual({ code: 1, stdout: `CAP_EXCEEDED: ${TOO_LARGE}\n` });
    expect(refused).toEqual(refusedByUpload);
    expect(requests).toEqual([`GET ${SCHEMA}`]);
  });

  test("refuses that file in its dry run as the call does, sending nothing but the read of the limits", async () => {
    const path = sparseArchive(CAP + 1);
    const dry = await uploadOf(path, ["--dry-run"]);
    expect(requests).toEqual([`GET ${SCHEMA}`]);

    requests.length = 0;
    const call = await uploadOf(path);
    expect(call).toEqual({ code: 1, stdout: `CAP_EXCEEDED: ${TOO_LARGE}\n` });
    expect(dry).toEqual(call);
    expect(requests).toEqual([`GET ${SCHEMA}`]);
  });

  test("uploads a file exactly at the cap the server's limits name", async () => {
    const written = await uploadOf(sparseArchive(CAP));
    expect(written.code, written.stdout).toBe(0);
    expect(requests).toEqual([`GET ${SCHEMA}`, `GET ${LIST}`, `POST ${UPLOADS}`]);
  });

  test.each([
    [
      "answers 404 NO_ROUTE, as a server older than the route does",
      1,
      () =>
        Response.json(
          {
            code: "NO_ROUTE",
            error: `no route for GET ${SCHEMA}`,
            hint: "GET /api/v2 lists every route",
          },
          { status: 404 }
        ),
    ],
    ["answers 200 with null", 1, () => Response.json(null)],
    [
      "fails with Dispatch's 500",
      1,
      () => Response.json({ code: "INTERNAL", error: "internal error" }, { status: 500 }),
    ],
    [
      "loses its connection",
      2,
      (): Response => {
        throw Object.assign(new TypeError("The socket connection was closed"), {
          code: "ECONNRESET",
        });
      },
    ],
  ])(
    "uploads a file one byte past the cap where the read of the limits %s",
    async (_how, reads, answer) => {
      schema = answer;
      const written = await uploadOf(sparseArchive(CAP + 1));
      expect(written.code, written.stdout).toBe(0);
      expect(requests).toEqual([
        ...Array<string>(reads).fill(`GET ${SCHEMA}`),
        `GET ${LIST}`,
        `POST ${UPLOADS}`,
      ]);
    }
  );

  test("uploads a file at the client's own bound without reading the limits", async () => {
    schema = answerOfCap(PICTURE_UPLOAD_MAX_BYTES - 1);
    const written = await uploadOf(sparseArchive(PICTURE_UPLOAD_MAX_BYTES));
    expect(written.code, written.stdout).toBe(0);
    expect(requests).toEqual([`GET ${LIST}`, `POST ${UPLOADS}`]);
  });
});
