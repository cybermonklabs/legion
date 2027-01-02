import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { type ShellMountContribution, SIGN_IN_NOTE_ID } from "./contributions/mount";
import { SignInPage } from "./message-pages";
import { MOUNTS } from "./mounts.generated";

test("the sign-in page draws a mount of the place signed-out, and its link says the mount's note", () => {
  const mounts = MOUNTS as ShellMountContribution[];
  mounts.push({
    id: "search",
    Mount: () => <p id={SIGN_IN_NOTE_ID}>Words of a feature</p>,
    order: 1,
    place: "signed-out",
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <SignInPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(screen.getByText("Words of a feature")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toHaveAccessibleDescription(
      "Words of a feature"
    );
  } finally {
    view.unmount();
    mounts.pop();
  }
});
