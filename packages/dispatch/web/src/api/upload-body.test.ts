import { expect, test } from "bun:test";

import { createApiClient, type DispatchApiClient, type FetchImplementation } from "./client";

// An upload over a document the owner already holds names the token of the version it replaces,
// and the document's count of deletes that version was read at. The client builds that upload as
// JSON for text and as a multipart form for a file, and each shape must carry both as the server
// reads them: the JSON body's `precondition` object and `delete_count` number, and the form's
// `precondition` field holding that object's JSON and `delete_count` field holding the number's
// text. A token dropped from either shape is refused by this server, and a server before it would
// replace the document unchecked; a count dropped is read as 0, which a document deleted and
// restored since refuses. These rows read the body the client handed to fetch, below every spy a
// page test puts on `api.uploadArtifact`.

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

test("a text upload carries the count of deletes its base was read at in its JSON body", async () => {
  const { api, sent } = recordingClient();
  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      content: "# Notes\n\nSecond version.\n",
      delete_count: 3,
      name: "notes.md",
      precondition: { document: TOKEN },
    },
    bounds
  );
  expect(JSON.parse(sent().body as string).delete_count).toBe(3);
});

test("a file upload carries the count as the form's delete_count field, the number's text", async () => {
  const { api, sent } = recordingClient();
  await api.uploadArtifact(
    { project: "CORE" },
    { delete_count: 3, file: markdown(), name: "notes.md", precondition: { document: TOKEN } },
    bounds
  );
  expect((sent().body as FormData).get("delete_count")).toBe("3");
});

// An upload naming no token sends no precondition field: the server answers an empty field as none,
// and reads any other value as a token, refusing one that is not (`multipartJSONField` in the
// server's `api/artifacts.go`). One naming no count sends no count: its read answered none.
test("an upload that names no token and no count sends neither, in either shape", async () => {
  const text = recordingClient();
  await text.api.uploadArtifact(
    { issue: "CORE-1" },
    { content: "# New\n", name: "new.md" },
    bounds
  );
  const json = Object.keys(JSON.parse(text.sent().body as string));
  expect(json).not.toContain("precondition");
  expect(json).not.toContain("delete_count");

  const file = recordingClient();
  await file.api.uploadArtifact({ issue: "CORE-1" }, { file: markdown(), name: "new.md" }, bounds);
  const form = file.sent().body as FormData;
  expect(form.has("precondition")).toBe(false);
  expect(form.has("delete_count")).toBe(false);
});
