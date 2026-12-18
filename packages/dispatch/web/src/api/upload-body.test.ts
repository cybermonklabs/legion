import { expect, test } from "bun:test";

import { runningPage } from "../__tests__/running-page";
import {
  createApiClient,
  type DispatchApiClient,
  type FetchImplementation,
  xhrUpload,
} from "./client";
import { webBrowserIdentifier, webTabIdentifier } from "./request-context";

// An upload over a document the owner already holds names the token of the version it replaces
// (INFRA-1503). The client builds that upload as JSON for text and as a multipart form for a file,
// and each shape must carry the token as the server reads it: the JSON body's `precondition`
// object, and the form's `precondition` field holding that object's JSON. A token dropped from
// either shape is refused by this server, and a server before it would replace the document
// unchecked. These rows read the body the client handed to fetch, below every spy a page test
// puts on `api.uploadArtifact`.

const TOKEN = "sha256:the-version-this-upload-replaces";

/** A client whose every request is answered as a stored upload, and the request it was sent. */
function recordingClient(): {
  api: DispatchApiClient;
  sent: () => { path: string; body: unknown };
} {
  let last: { path: string; body: unknown } | undefined;
  const fetchImpl: FetchImplementation = async (input, init) => {
    last = { path: input.toString(), body: init?.body };
    return Response.json(
      {
        artifact: { id: "artifact-1", issue_key: "CORE-1", name: "notes.md", slug: "notes-md" },
        version: { number: 2 },
      },
      { status: 201 }
    );
  };
  return {
    api: createApiClient(fetchImpl),
    sent: () => {
      if (last === undefined) throw new Error("the client sent no request");
      return last;
    },
  };
}

const bounds = { key: "upload-body-test" };
const markdown = () =>
  new File(["# Notes\n\nSecond version.\n"], "notes.md", { type: "text/markdown" });

test("a text upload carries the token of the version it replaces in its JSON body", async () => {
  const { api, sent } = recordingClient();
  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      content: "# Notes\n\nSecond version.\n",
      name: "notes.md",
      precondition: { document: TOKEN },
    },
    bounds
  );
  const { body, path } = sent();
  expect(path).toEndWith("/api/v1/issues/CORE-1/artifacts");
  expect(typeof body).toBe("string");
  expect(JSON.parse(body as string).precondition).toEqual({ document: TOKEN });
});

test("a file upload carries the token as the form's precondition field", async () => {
  const { api, sent } = recordingClient();
  await api.uploadArtifact(
    { project: "CORE" },
    { file: markdown(), name: "notes.md", precondition: { document: TOKEN } },
    bounds
  );
  const { body, path } = sent();
  expect(path).toEndWith("/api/v1/projects/CORE/artifacts");
  expect(body).toBeInstanceOf(FormData);
  expect((body as FormData).get("precondition")).toBe(JSON.stringify({ document: TOKEN }));
});

// An upload naming no token sends no precondition field: the server answers an empty field as none,
// and reads any other value as a token, refusing one that is not (multipartJSONField,
// artifacts.go:353-357).
test("an upload that names no token sends no precondition, in either shape", async () => {
  const text = recordingClient();
  await text.api.uploadArtifact(
    { issue: "CORE-1" },
    { content: "# New\n", name: "new.md" },
    bounds
  );
  expect(Object.keys(JSON.parse(text.sent().body as string))).not.toContain("precondition");

  const file = recordingClient();
  await file.api.uploadArtifact({ issue: "CORE-1" }, { file: markdown(), name: "new.md" }, bounds);
  expect((file.sent().body as FormData).has("precondition")).toBe(false);
});

/** An `XMLHttpRequest` the page sends an upload through (`xhrUpload`), which records each request
 *  header as the page sets it (`setRequestHeader`, the one way a header reaches an XHR) and,
 *  once sent, answers with `status` and `body`. */
class RecordingXhr {
  readonly HEADERS_RECEIVED = 2;
  readonly headers: [string, string][] = [];
  readonly upload: { onprogress: ((event: ProgressEvent) => void) | null } = { onprogress: null };
  readyState = 0;
  status = 0;
  statusText = "";
  responseText = "";
  withCredentials = false;
  onprogress: (() => void) | null = null;
  onreadystatechange: (() => void) | null = null;
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onabort: (() => void) | null = null;

  constructor(
    private readonly answer: number,
    private readonly body: unknown
  ) {}

  open(): void {}

  setRequestHeader(name: string, value: string): void {
    this.headers.push([name, value]);
  }

  getAllResponseHeaders(): string {
    return "content-type: application/json\r\n";
  }

  abort(): void {
    this.onabort?.();
  }

  send(): void {
    queueMicrotask(() => {
      this.status = this.answer;
      this.responseText = JSON.stringify(this.body);
      this.readyState = 4;
      this.onload?.();
    });
  }
}

// The twin of `client.test.ts`'s row of the same name, through the upload transport the page's
// own client sends a file by: every attempt of an upload names the page's build, its browser, its
// tab and that it is a write, the attempt sent again after a no-route answer included.
test("every request names the build, the browser, the tab and its read", async () => {
  const script = runningPage("/assets/index-current.js");
  const sent: RecordingXhr[] = [];
  const answers = [
    new RecordingXhr(404, {
      code: "NOT_FOUND",
      error: "no route for POST /api/v1/issues/CORE-1/artifacts",
    }),
    new RecordingXhr(201, {
      artifact: { id: "artifact-1", issue_key: "CORE-1", name: "notes.md", slug: "notes-md" },
      version: { number: 1 },
    }),
  ];
  const makeXhr = () => {
    const xhr = answers[sent.length];
    if (xhr === undefined) throw new Error(`unexpected upload ${sent.length + 1}`);
    sent.push(xhr);
    return xhr as unknown as XMLHttpRequest;
  };
  const unanswered: FetchImplementation = async (input) => {
    throw new Error(`the upload went by fetch to ${input.toString()}`);
  };
  const api = createApiClient(unanswered, xhrUpload(makeXhr), async () => {});
  try {
    await api.uploadArtifact({ issue: "CORE-1" }, { file: markdown(), name: "notes.md" }, bounds);
    expect(
      sent.map(({ headers }) => {
        const set = new Headers(headers);
        return {
          build: set.get("Dispatch-Web-Build"),
          browser: set.get("Dispatch-Web-Browser"),
          tab: set.get("Dispatch-Web-Tab"),
          read: set.get("Dispatch-Web-Read"),
        };
      })
    ).toEqual(
      Array.from({ length: 2 }, () => ({
        build: "/assets/index-current.js",
        browser: webBrowserIdentifier(),
        tab: webTabIdentifier(),
        read: "write",
      }))
    );
  } finally {
    script.remove();
  }
});
