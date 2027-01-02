import { afterEach, expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import { KeymapProvider } from "../../components/KeymapProvider";
import { ConfirmDialog } from "./ConfirmDialog";

afterEach(cleanup);

test("a dangerous question draws its confirm in the red outline and every other in the primary look", () => {
  const look = (danger?: boolean) => {
    render(
      <KeymapProvider>
        <ConfirmDialog
          confirmLabel="Revoke"
          danger={danger}
          onCancel={() => undefined}
          onConfirm={() => undefined}
          title="Revoke it?"
        >
          Agents that use it stop working at once.
        </ConfirmDialog>
      </KeymapProvider>
    );
    const drawn = {
      cancel: screen.getByRole("button", { name: "Cancel" }).className,
      confirm: screen.getByRole("button", { name: "Revoke" }).className,
    };
    cleanup();
    return drawn;
  };
  const plain = look();
  const dangerous = look(true);
  expect(plain.confirm).not.toContain("danger");
  expect(dangerous.confirm).toContain("danger");
  expect(dangerous.cancel).toBe(plain.cancel);
});
