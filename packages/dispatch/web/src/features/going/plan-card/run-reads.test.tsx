import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";

import { appQueryClient } from "../../../__tests__/app-query-client";
import { api } from "../../../api/client";
import { changePlan, changeRun, planRow } from "./plan-fixture";
import { useRunRead } from "./useRun";

function Holder({ name }: { readonly name: string }) {
  const { run } = useRunRead("run-1");
  return (
    <p data-testid={name}>
      {run === undefined ? "reading" : run.undoable ? "Undo left" : "No Undo left"}
    </p>
  );
}

test("a run whose Undo touched no issue is read again when its card is drawn again, while the page still holds the run", async () => {
  const edited = changeRun({
    plan: changePlan([
      planRow(0, { class: "document", issue: undefined, item: "a-plan", state: "done" }),
    ]),
    state: "done",
    undoable: true,
  });
  let served = edited;
  const get = spyOn(api, "get").mockImplementation((() =>
    Promise.resolve(structuredClone(served))) as unknown as typeof api.get);
  const client = appQueryClient();
  const tree = (card: boolean) => (
    <QueryClientProvider client={client}>
      <Holder name="page" />
      {card ? <Holder name="card" /> : null}
    </QueryClientProvider>
  );
  const view = render(tree(true));
  try {
    await waitFor(() => expect(screen.getByTestId("card").textContent).toBe("Undo left"));
    view.rerender(tree(false));
    served = {
      ...edited,
      reversals: [{ fields: [{ field: "body", message: "", ok: true }], plan: 1, row: 0 }],
      undoable: false,
    };
    view.rerender(tree(true));
    await waitFor(() => expect(screen.getByTestId("card").textContent).toBe("No Undo left"), {
      timeout: 3_000,
    });
  } finally {
    get.mockRestore();
    view.unmount();
    client.clear();
  }
});
