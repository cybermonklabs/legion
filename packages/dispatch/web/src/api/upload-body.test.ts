import { expect, test } from "bun:test";

import { uploadedArtifact, uploadedProjectArtifact } from "../__tests__/fake-answers/artifacts";
import { received, serve } from "../__tests__/fake-server";
import { createApiClient } from "./client";

// An upload over a document the owner already holds names the token of the version it replaces
// (INFRA-1503). The client builds that upload as JSON for text and as a multipart form for a file,
// and each shape must carry the token as the server reads it: the JSON body's `precondition`
// object, and the form's `precondition` field holding that object's JSON. A token dropped from
// either shape is refused by this server, and a server before it would replace the document
// unchecked. These rows read the request the fake server received, below every spy a page test
// puts on `api.uploadArtifact`.

const TOKEN = "sha256:the-version-this-upload-replaces";
const bounds = { key: "upload-body-test" };
const markdown = () =>
  new File(["# Notes\n\nSecond version.\n"], "notes.md", { type: "text/markdown" });

test("a text upload carries the token of the version it replaces in its JSON body", async () => {
  serve("post", "/api/v2/issues/{key}/artifacts", uploadedArtifact());
  const api = createApiClient();
  await api.uploadArtifact(
    { issue: "CORE-1" },
    {
      content: "# Notes\n\nSecond version.\n",
      name: "notes.md",
      precondition: { document: TOKEN },
    },
    bounds
  );
  const [request] = received({ method: "post", route: "/api/v2/issues/{key}/artifacts" });
  expect(request?.path).toBe("/api/v2/issues/CORE-1/artifacts");
  expect(request?.headers["content-type"]).toContain("application/json");
  expect((request?.body as Record<string, unknown>)?.precondition).toEqual({ document: TOKEN });
});

test("a file upload carries the token as the form's precondition field", async () => {
  serve("post", "/api/v2/projects/{key}/artifacts", uploadedProjectArtifact());
  const api = createApiClient();
  await api.uploadArtifact(
    { project: "CORE" },
    { file: markdown(), name: "notes.md", precondition: { document: TOKEN } },
    bounds
  );
  const [request] = received({ method: "post", route: "/api/v2/projects/{key}/artifacts" });
  expect(request?.path).toBe("/api/v2/projects/CORE/artifacts");
  expect(request?.headers["content-type"]).toContain("multipart/form-data");
  expect((request?.body as Record<string, unknown>)?.precondition).toBe(
    JSON.stringify({ document: TOKEN })
  );
});

// An upload naming no token sends no precondition field: the server answers an empty field as none,
// and reads any other value as a token, refusing one that is not (multipartJSONField,
// artifacts.go:353-357).
test("an upload that names no token sends no precondition, in either shape", async () => {
  serve("post", "/api/v2/issues/{key}/artifacts", uploadedArtifact());
  const api = createApiClient();
  await api.uploadArtifact({ issue: "CORE-1" }, { content: "# New\n", name: "new.md" }, bounds);
  await api.uploadArtifact({ issue: "CORE-1" }, { file: markdown(), name: "new.md" }, bounds);
  const [textRequest, fileRequest] = received({
    method: "post",
    route: "/api/v2/issues/{key}/artifacts",
  });
  expect(Object.keys(textRequest?.body as Record<string, unknown>)).not.toContain("precondition");
  expect(Object.keys(fileRequest?.body as Record<string, unknown>)).not.toContain("precondition");
});
