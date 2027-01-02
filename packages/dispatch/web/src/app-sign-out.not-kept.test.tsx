import { expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { keptWrites } from "./__tests__/kept-sends-harness";
import { ApiError, api } from "./api/client";
import { aliceWrite, renderApp } from "./app-sign-out-fixture";
import { writesOf } from "./features/writes/useWrites";
import { plainWrite } from "./features/writes/write-store";

test("a lapsed tab's sign-in page says which writes leaving it drops, beside them and on its link: a machine login code's lookup, and an upload whose file the tab could not store", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const spies = [
    spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: true,
    }),
    spyOn(api, "getMachineLogins").mockResolvedValue([]),
  ];
  const lookup = spyOn(api, "lookupMachineCredential").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const app = renderApp({
    at: "/credentials/machine",
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  try {
    await user.click(await screen.findByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));
    await waitFor(() => expect(lookup).toHaveBeenCalledTimes(1));
    void aliceWrite(app.queryClient, [], "CORE-7 set to todo");
    const file = new File(["spec body"], "spec.md");
    spyOn(file, "arrayBuffer").mockRejectedValue(new DOMException("Gone.", "NotFoundError"));
    act(() => {
      void writesOf(app.queryClient)
        .run({
          detail: null,
          file,
          kind: plainWrite,
          label: "Upload of spec.md",
          method: "POST",
          presentation: "indicator",
          write: () => Promise.reject(new ApiError(413, { code: "TOO_LARGE", error: "too large" })),
        })
        .catch(() => undefined);
    });
    await waitFor(() =>
      expect(
        writesOf(app.queryClient)
          .rows()
          .map((row) => row.status)
      ).toEqual(["sending", "sending", "refused"])
    );
    expect(keptWrites()).toHaveLength(1);

    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    expect(
      await screen.findByRole("link", { name: "Sign in with Google" }),
      "the sign-in page is not drawn"
    ).toBeInTheDocument();
    const lists = screen.getAllByRole("list").map((list) => [
      list.previousElementSibling?.textContent,
      within(list)
        .getAllByRole("listitem")
        .map((row) => row.querySelector("span")?.textContent),
    ]);
    expect(Object.fromEntries(lists)).toEqual({
      "Kept until you sign in again as alice:": ["CORE-7 set to todo"],
      "Leaving this page drops this. Check it after you sign in as alice, and do it again if needed:":
        ["Lookup of a machine login code", "Upload of spec.md — Not saved"],
    });
    const link = screen.getByRole("link", { name: "Sign in with Google" });
    expect(link).toHaveAccessibleDescription(
      "Leaving this page drops this. Check it after you sign in as alice, and do it again if needed:"
    );
    expect(
      within(screen.getByRole("region", { name: "Changes not kept" })).getAllByRole("listitem")
    ).toHaveLength(2);
  } finally {
    app.teardown();
    lookup.mockRestore();
    for (const spy of spies) spy.mockRestore();
  }
});
