import { expect, spyOn, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { renderApp } from "../../app-sign-out-fixture";
import { everyKind } from "./write-kind";
import { Writes } from "./write-store";

const registered = () => [...everyKind()].map(({ name }) => name).sort();

test("every write kind is registered before a reload's kept writes resume on /inbox", async () => {
  const atResume: string[][] = [];
  const resume = spyOn(Writes.prototype, "resume").mockImplementation(() => {
    atResume.push(registered());
  });
  const app = renderApp({
    at: "/inbox",
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  try {
    await waitFor(() => expect(resume).toHaveBeenCalledWith("alice"));
    await import("../../writes.generated");
    expect(atResume[0]).toContain("inbox-compose-broadcast");
    expect(atResume[0]).toEqual(registered());
  } finally {
    app.teardown();
    resume.mockRestore();
  }
});
