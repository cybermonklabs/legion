import { beforeEach, describe, expect, test } from "bun:test";
import { truncateSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { runDispatchCli } from "../dispatch-cli";
import { resetAdviceMemory } from "../dispatch-execute";
import { PICTURE_UPLOAD_MAX_BYTES } from "../dispatch-pictures";

// `dispatch artifact --path` of a file Dispatch stores as its bytes, past the most one upload
// carries on today's server, reads the server's own cap (`GET /api/v2/limit-set`) first, and
// refuses a file past it in the words the server refuses such an upload with, sending nothing; its
// dry run refuses it alike. A server that names no cap, and a read that fails, leave the file to
// the upload, as before.
// Each row runs the command whole, through runDispatchCli, against a stand-in Dispatch that
// records each request. Each file is sparse, so no row writes its bytes to disk.

const makeDirectory = temporaryDirectories("artifact-upload-cap");

/** The Dispatch bearer each command is handed. */
const TOKEN = fixtureSecret("dsp");

/** The stand-in deployment's cap: past the client's own bound, so the client asks about a file
 *  at it too. */
const CAP = PICTURE_UPLOAD_MAX_BYTES + 1024 * 1024;

/** The words the stand-in refuses a file past CAP with, which name the deployment's place for
 *  larger files. */
const TOO_LARGE =
  "file too large: this Dispatch stores at most 26 MiB; put a larger file at " +
  "https://files.internal.example/large and link it";

const LIMIT_SET = "/api/v2/limit-set";
const ARTIFACTS = "/api/v1/issues/DSP-1/artifacts";

/** The upload's route, whose declared answer a stored upload serves (`routeAnswer`). */
const UPLOAD = "POST /api/v1/issues/{key}/artifacts";

/** The bounds `GET /api/v1/limits` answers, which the limit set carries beside the file cap. */
const LIMITS = {
  block_units: 8000,
  item_blocks: 500,
  ask_options: 10,
  ask_units: 2000,
  event_body_units: 4000,
  request_bytes: 1048576,
  document_bytes: 1048576,
  handoff_bytes: 262144,
};

/** The first bytes of a gzip stream, which the sparse rest of each file follows. */
const GZIP_HEAD = new Uint8Array([0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x03]);

/** How the stand-in answers `GET /api/v2/limit-set` and the upload, set by each row. */
let limitSet: () => Response;
let upload: () => Response;
/** Every request the stand-in was sent, as `<METHOD> <path>`. */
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

// Behind Dispatch's keyed layer: the upload's answers, its refusals among them, name its key back.
const stubDispatch = keyedLayer(
  async (input: RequestInfo | URL, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const { pathname } = new URL(String(input));
    requests.push(`${method} ${pathname}`);
    if (method === "GET" && pathname === LIMIT_SET) return limitSet();
    if (method === "GET" && pathname === ARTIFACTS) return Response.json([]);
    if (method === "POST" && pathname === ARTIFACTS) return upload();
    return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
  },
  { judged: (response) => response.status !== 404 }
) as typeof fetch;

beforeEach(() => {
  limitSet = () => Response.json({ ...LIMITS, file_bytes: CAP, file_too_large: TOO_LARGE });
  upload = stored;
  requests.length = 0;
  stateDir = makeDirectory();
  resetAdviceMemory();
});

/** A `.tar.gz` of `size` bytes in the row's directory, all but its head a hole. */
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
  test("refuses a file one byte past the cap the limit set names in the server's words, as the server's upload refuses it, and sends no upload", async () => {
    const path = sparseArchive(CAP + 1);
    limitSet = () =>
      Response.json({ code: "NO_ROUTE", error: `no route for GET ${LIMIT_SET}` }, { status: 404 });
    upload = () => Response.json({ code: "CAP_EXCEEDED", error: TOO_LARGE }, { status: 413 });
    const refusedByUpload = await uploadOf(path);
    expect(requests).toEqual([`GET ${LIMIT_SET}`, `GET ${ARTIFACTS}`, `POST ${ARTIFACTS}`]);

    requests.length = 0;
    limitSet = () => Response.json({ ...LIMITS, file_bytes: CAP, file_too_large: TOO_LARGE });
    upload = stored;
    const refused = await uploadOf(path);
    expect(refused).toEqual({ code: 1, stdout: `CAP_EXCEEDED: ${TOO_LARGE}\n` });
    expect(refused).toEqual(refusedByUpload);
    expect(requests).toEqual([`GET ${LIMIT_SET}`]);
  });

  test("refuses that file in its dry run as the call does, sending nothing but the limit set's read", async () => {
    const path = sparseArchive(CAP + 1);
    const dry = await uploadOf(path, ["--dry-run"]);
    expect(requests).toEqual([`GET ${LIMIT_SET}`]);

    requests.length = 0;
    const call = await uploadOf(path);
    expect(call).toEqual({ code: 1, stdout: `CAP_EXCEEDED: ${TOO_LARGE}\n` });
    expect(dry).toEqual(call);
    expect(requests).toEqual([`GET ${LIMIT_SET}`]);
  });

  test("uploads a file exactly at the cap the limit set names", async () => {
    const written = await uploadOf(sparseArchive(CAP));
    expect(written.code, written.stdout).toBe(0);
    expect(requests).toEqual([`GET ${LIMIT_SET}`, `GET ${ARTIFACTS}`, `POST ${ARTIFACTS}`]);
  });

  test.each([
    [
      "answers 404 NO_ROUTE, as a server older than the route does",
      () =>
        Response.json(
          {
            code: "NO_ROUTE",
            error: `no route for GET ${LIMIT_SET}`,
            hint: "GET /api/v2 lists every route",
          },
          { status: 404 }
        ),
    ],
    [
      "answers no file_bytes, as a server older than the file cap does",
      () => Response.json(LIMITS),
    ],
    [
      "fails with Dispatch's 500",
      () => Response.json({ code: "INTERNAL", error: "internal error" }, { status: 500 }),
    ],
    [
      "loses its connection",
      (): Response => {
        throw Object.assign(new TypeError("The socket connection was closed"), {
          code: "ECONNRESET",
        });
      },
    ],
  ])("uploads a file one byte past the cap where the limit set's read %s", async (_how, answer) => {
    limitSet = answer;
    const written = await uploadOf(sparseArchive(CAP + 1));
    expect(written.code, written.stdout).toBe(0);
    expect(requests).toEqual([`GET ${LIMIT_SET}`, `GET ${ARTIFACTS}`, `POST ${ARTIFACTS}`]);
  });

  test("uploads a file at the client's own bound without reading the limit set", async () => {
    limitSet = () =>
      Response.json({
        ...LIMITS,
        file_bytes: PICTURE_UPLOAD_MAX_BYTES - 1,
        file_too_large: TOO_LARGE,
      });
    const written = await uploadOf(sparseArchive(PICTURE_UPLOAD_MAX_BYTES));
    expect(written.code, written.stdout).toBe(0);
    expect(requests).toEqual([`GET ${ARTIFACTS}`, `POST ${ARTIFACTS}`]);
  });
});
