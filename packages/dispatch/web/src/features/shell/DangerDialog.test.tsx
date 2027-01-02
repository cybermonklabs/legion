import { afterEach, expect, mock, test } from "bun:test";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { KeymapProvider } from "../../components/KeymapProvider";
import { DangerDialog } from "./DangerDialog";

afterEach(cleanup);

test("a dangerous question puts the focus on Cancel and draws only its confirm in red, and each button does one thing", async () => {
  const onCancel = mock(() => undefined);
  const onConfirm = mock(() => undefined);
  render(
    <KeymapProvider>
      <DangerDialog
        confirmLabel="Revoke"
        onCancel={onCancel}
        onConfirm={onConfirm}
        title="Revoke it?"
      >
        Agents that use it stop working at once.
      </DangerDialog>
    </KeymapProvider>
  );
  const cancel = screen.getByRole("button", { name: "Cancel" });
  const confirm = screen.getByRole("button", { name: "Revoke" });
  await waitFor(() => expect(document.activeElement).toBe(cancel));
  expect(cancel.className).not.toContain("danger");
  expect(confirm.className).toContain("danger");

  cancel.click();
  expect([onCancel.mock.calls.length, onConfirm.mock.calls.length]).toEqual([1, 0]);
  confirm.click();
  expect([onCancel.mock.calls.length, onConfirm.mock.calls.length]).toEqual([1, 1]);
});
