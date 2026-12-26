import { expect, test } from "bun:test";
import type { PasskeyEnrollmentOptions } from "@legion/contracts";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { createdPasskeyJSON, enrollmentOptions } from "../../__tests__/fake-passkeys";
import { wholeText } from "../../__tests__/whole-text";
import { ApiError, NetworkError } from "../../api/client";
import { invited, renderSignInApp, token } from "./signin-fixture";

const address = `/enroll#${token}`;

test("no fragment: page opens with This link is incomplete and no button", async () => {
  const page = renderSignInApp("/enroll");
  try {
    expect(await screen.findByRole("alert")).toHaveTextContent("This link is incomplete");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(page.begin).not.toHaveBeenCalled();
    expect(page.who).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});

test("fragment: page opens, replaces the address before begin, and shows loading", async () => {
  const answer = Promise.withResolvers<PasskeyEnrollmentOptions>();
  const page = renderSignInApp(address, true, () => {
    expect(window.location.hash).toBe("");
    return answer.promise;
  });
  try {
    expect(screen.getByLabelText("address")).toHaveTextContent(/^\/enroll$/);
    expect(screen.getByText("Checking the link…")).toHaveAttribute("role", "status");
    expect(page.begin.mock.calls).toEqual([[token]]);
    expect(page.who).not.toHaveBeenCalled();
    expect(JSON.stringify(page.client.getQueryCache().getAll())).not.toContain(token);
    await act(async () => answer.resolve(enrollmentOptions(invited)));
    await screen.findByRole("button", { name: "Create a passkey" });
  } finally {
    page.dispose();
  }
});

test("loading: begin 200 names its invited email and offers Create a passkey", async () => {
  const page = renderSignInApp(address);
  try {
    await screen.findByRole("button", { name: "Create a passkey" });
    expect(screen.getByText(invited)).toBeInTheDocument();
    expect(page.browser?.create).not.toHaveBeenCalled();
    expect(page.finish).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});

test("loading: a used link shows its refusal and Sign in with a passkey", async () => {
  const page = renderSignInApp(address, true, async () => {
    throw new ApiError(410, { code: "INVITATION_USED", error: "Used" });
  });
  try {
    expect(await screen.findByRole("alert")).toHaveTextContent("This link has been used already");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole("link", { name: "Sign in with a passkey" }));
    await screen.findByRole("button", { name: "Sign in with a passkey" });
  } finally {
    page.dispose();
  }
});

test("a superseded enrollment finish offers sign-in instead of retrying the spent link", async () => {
  const page = renderSignInApp(address);
  try {
    page.finish.mockRejectedValueOnce(
      new ApiError(409, { code: "SIGNIN_SUPERSEDED", error: "Session ended" })
    );
    await userEvent.setup().click(await screen.findByRole("button", { name: "Create a passkey" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("This enrollment link was used");
    expect(screen.getByRole("link", { name: "Sign in with a passkey" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Try again" })).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test.each([
  "INVITATION_EXPIRED",
  "INVITATION_UNKNOWN",
  "INVITATION_NOT_LISTED",
  "WORKSPACE_ADDRESS",
])("loading: begin refuses %s permanently with no button", async (code) => {
  const page = renderSignInApp(address, true, async () => {
    throw new ApiError(403, { code, error: code });
  });
  try {
    await screen.findByRole("alert");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test.each([
  new ApiError(429, { code: "PASSKEY_RATE_LIMITED", error: "Too many" }),
  new NetworkError("/auth/passkey/register/begin", new TypeError("Connection lost")),
])("loading: begin 429 or network failure shows a refusal and Try again (%s)", async (error) => {
  let failed = true;
  const page = renderSignInApp(address, true, async () => {
    if (failed) throw error;
    return enrollmentOptions(invited);
  });
  try {
    await screen.findByRole("button", { name: "Try again" });
    expect(screen.getByRole("alert")).toBeInTheDocument();
    failed = false;
    await userEvent.setup().click(screen.getByRole("button", { name: "Try again" }));
    await screen.findByRole("button", { name: "Create a passkey" });
    expect(page.begin).toHaveBeenCalledTimes(2);
  } finally {
    page.dispose();
  }
});

test("any state: no WebAuthn shows This browser cannot make a passkey and no button", async () => {
  const page = renderSignInApp(address, false);
  try {
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "This browser cannot make a passkey"
    );
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(page.begin).not.toHaveBeenCalled();
    expect(screen.getByLabelText("address")).toHaveTextContent(/^\/enroll$/);
  } finally {
    page.dispose();
  }
});

test("ready: Create a passkey begins fresh, creates, finishes, and ignores same-task presses", async () => {
  const page = renderSignInApp(address);
  const answer = Promise.withResolvers<PasskeyEnrollmentOptions>();
  try {
    const button = await screen.findByRole("button", { name: "Create a passkey" });
    page.begin.mockReturnValueOnce(answer.promise);
    act(() => {
      button.click();
      button.click();
    });
    expect(button).toHaveAttribute("aria-disabled", "true");
    await waitFor(() => expect(page.begin).toHaveBeenCalledTimes(2));
    expect(page.browser?.create).not.toHaveBeenCalled();
    await act(async () => answer.resolve(enrollmentOptions(invited)));
    await screen.findByText(wholeText(`Signed in as ${invited}`));
    expect(page.finish).toHaveBeenCalledWith(createdPasskeyJSON);
    expect(page.finish).toHaveBeenCalledTimes(1);
    const asked = page.browser?.create.mock.calls[0]?.[0].publicKey;
    expect(asked?.authenticatorSelection).toEqual({
      residentKey: "required",
      userVerification: "required",
    });
    expect(asked?.user.name).toBe(invited);
  } finally {
    page.dispose();
  }
});

test("creating: finish 200 resets cached reads and moves to the signed-in shell at /", async () => {
  const page = renderSignInApp(address);
  try {
    const button = await screen.findByRole("button", { name: "Create a passkey" });
    page.client.setQueryData(["old-person-private-data"], { secret: "old" });
    await userEvent.setup().click(button);
    await screen.findByText(wholeText(`Signed in as ${invited}`));
    expect(screen.getByLabelText("address")).toHaveTextContent(/^\/$/);
    expect(page.client.getQueryData(["old-person-private-data"])).toBeUndefined();
    expect(page.who).toHaveBeenCalled();
    expect(page.client.getQueryData(["whoami"])).toMatchObject({ login: invited });
  } finally {
    page.dispose();
  }
});

test("creating: cancellation returns to ready with No passkey was made", async () => {
  const page = renderSignInApp(address);
  page.browser?.create.mockRejectedValueOnce(new DOMException("Cancelled", "NotAllowedError"));
  try {
    await userEvent.setup().click(await screen.findByRole("button", { name: "Create a passkey" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("No passkey was made");
    expect(screen.getByRole("button", { name: "Create a passkey" })).not.toHaveAttribute(
      "aria-disabled"
    );
    expect(page.finish).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});

test("creating: CEREMONY_EXPIRED returns to ready and Try again starts a new ceremony", async () => {
  const page = renderSignInApp(address);
  page.finish.mockRejectedValueOnce(
    new ApiError(400, { code: "CEREMONY_EXPIRED", error: "Ended" })
  );
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Create a passkey" }));
    await user.click(await screen.findByRole("button", { name: "Try again" }));
    await screen.findByText(wholeText(`Signed in as ${invited}`));
    expect(page.begin).toHaveBeenCalledTimes(3);
    expect(page.finish).toHaveBeenCalledTimes(2);
  } finally {
    page.dispose();
  }
});

test("creating: a permanent finish refusal removes every ceremony button", async () => {
  const page = renderSignInApp(address);
  page.finish.mockRejectedValueOnce(
    new ApiError(403, { code: "INVITATION_NOT_LISTED", error: "Not invited" })
  );
  try {
    await userEvent.setup().click(await screen.findByRole("button", { name: "Create a passkey" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("This email is no longer invited");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test("reloaded: a scrubbed history entry says Open the link again from its message", async () => {
  const first = renderSignInApp(address);
  let state: unknown;
  try {
    await screen.findByRole("button", { name: "Create a passkey" });
    state = JSON.parse(screen.getByLabelText("address").dataset.state ?? "null");
  } finally {
    first.dispose();
  }
  const page = renderSignInApp({ pathname: "/enroll", state });
  try {
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Open the link again from its message"
    );
    expect(page.begin).not.toHaveBeenCalled();
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});
