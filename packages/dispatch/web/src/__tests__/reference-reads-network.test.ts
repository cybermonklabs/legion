import { expect, test } from "bun:test";
import { api } from "../api/client";
import { requestsThatReachedNetwork } from "./network";

test("a member whose single read nothing answers still reaches the network and is reported", async () => {
  await api.getReferenceReads(["/api/v1/asks/ask-unmocked"]).catch(() => undefined);
  expect(requestsThatReachedNetwork()).toEqual(["GET /api/v1/asks/ask-unmocked"]);
});
