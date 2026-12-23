import { expect, test } from "bun:test";
import { requestsThatReachedNetwork } from "./network";

test("a read no handler answers is reported with its method and path", async () => {
  const response = await fetch("/api/v1/issues/NO-HANDLER");
  expect(response.ok).toBe(false);
  expect(requestsThatReachedNetwork()).toEqual(["GET /api/v1/issues/NO-HANDLER"]);
});

test("an upload no handler answers is reported with its method and path", async () => {
  const { promise, resolve } = Promise.withResolvers<void>();
  const upload = new XMLHttpRequest();
  upload.onload = () => resolve();
  upload.onerror = () => resolve();
  upload.open("POST", "/api/v1/issues/NO-HANDLER/artifacts");
  upload.send(new FormData());
  await promise;
  expect(requestsThatReachedNetwork()).toEqual(["POST /api/v1/issues/NO-HANDLER/artifacts"]);
});

test("a request a handler answers is not reported", async () => {
  const response = await fetch("/api/v1/agents");
  expect(response.status).toBe(200);
  expect(await response.json()).toEqual([]);
  expect(requestsThatReachedNetwork()).toEqual([]);
});
