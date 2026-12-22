import { expect, test } from "bun:test";
import type { PasskeyRequestOptions } from "@legion/contracts";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { passkeySignatureJSON, signInOptions } from "../../__tests__/fake-passkeys";
import { wholeText } from "../../__tests__/whole-text";
import { ApiError, NetworkError } from "../../api/client";
import { invited, renderSignInApp } from "./signin-fixture";

test("signed out: the page offers Sign in with a passkey beside Sign in with Google", async () => {
  const page = renderSignInApp();
  try {
    const passkey = await screen.findByRole("button", { name: "Sign in with a passkey" });
    const google = screen.getByRole("link", { name: "Sign in with Google" });
    expect(google).toHaveAttribute("href", "/auth/start?next=%2F");
    expect(google.parentElement).toContainElement(passkey);
    expect(page.loginBegin).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});

test("idle: a press begins, gets and finishes once despite same-task double presses", async () => {
  const page = renderSignInApp();
  const answer = Promise.withResolvers<PasskeyRequestOptions>();
  page.loginBegin.mockReturnValueOnce(answer.promise);
  try {
    const button = await screen.findByRole("button", { name: "Sign in with a passkey" });
    act(() => {
      button.click();
      button.click();
    });
    expect(button).toHaveAttribute("aria-disabled", "true");
    await waitFor(() => expect(page.loginBegin).toHaveBeenCalledTimes(1));
    expect(page.browser?.get).not.toHaveBeenCalled();
    await act(async () => answer.resolve(signInOptions));
    await screen.findByText(wholeText(`Signed in as ${invited}`));
    expect(page.browser?.get).toHaveBeenCalledTimes(1);
    expect(page.browser?.get.mock.calls[0]?.[0].publicKey).toMatchObject({
      userVerification: "required",
      rpId: "localhost",
    });
    expect(page.browser?.get.mock.calls[0]?.[0].publicKey?.allowCredentials).toBeUndefined();
    expect(page.loginFinish).toHaveBeenCalledTimes(1);
    expect(page.loginFinish).toHaveBeenCalledWith(passkeySignatureJSON);
  } finally {
    page.dispose();
  }
});

test("signing in: finish 200 rereads whoami, drops old cached reads and opens the shell", async () => {
  const page = renderSignInApp();
  try {
    const button = await screen.findByRole("button", { name: "Sign in with a passkey" });
    const before = page.who.mock.calls.length;
    page.client.setQueryData(["previous-session-data"], { old: true });
    await userEvent.setup().click(button);
    await screen.findByText(wholeText(`Signed in as ${invited}`));
    expect(page.who.mock.calls.length).toBeGreaterThan(before);
    expect(page.client.getQueryData(["previous-session-data"])).toBeUndefined();
    expect(page.client.getQueryData(["whoami"])).toMatchObject({ login: invited });
  } finally {
    page.dispose();
  }
});

test("signing in: cancellation returns to idle without a message", async () => {
  const page = renderSignInApp();
  page.browser?.get.mockRejectedValueOnce(new DOMException("Cancelled", "NotAllowedError"));
  try {
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Sign in with a passkey" }));
    await screen.findByRole("button", { name: "Sign in with a passkey" });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(page.loginFinish).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});

test.each(["PASSKEY_UNKNOWN", "NOT_LISTED", "WORKSPACE_ADDRESS", "PASSKEY_SIGN_COUNT"])(
  "signing in: %s shows its refusal beside a still-available button",
  async (code) => {
    const page = renderSignInApp();
    page.loginFinish.mockRejectedValueOnce(new ApiError(403, { code, error: code }));
    try {
      await userEvent
        .setup()
        .click(await screen.findByRole("button", { name: "Sign in with a passkey" }));
      expect(await screen.findByRole("alert")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Sign in with a passkey" })).not.toHaveAttribute(
        "aria-disabled"
      );
      expect(screen.queryByRole("button", { name: "Try again" })).not.toBeInTheDocument();
    } finally {
      page.dispose();
    }
  }
);

test.each([
  new ApiError(429, { code: "PASSKEY_RATE_LIMITED", error: "Too many" }),
  new NetworkError("/auth/passkey/login/begin", new TypeError("Connection lost")),
])("signing in: 429 or network failure offers a refusal and Try again (%s)", async (error) => {
  const page = renderSignInApp();
  page.loginBegin.mockRejectedValueOnce(error);
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Sign in with a passkey" }));
    await user.click(await screen.findByRole("button", { name: "Try again" }));
    await screen.findByText(wholeText(`Signed in as ${invited}`));
    expect(page.loginBegin).toHaveBeenCalledTimes(2);
    expect(page.loginFinish).toHaveBeenCalledTimes(1);
  } finally {
    page.dispose();
  }
});

test("idle: pressing without WebAuthn says This browser cannot use a passkey", async () => {
  const page = renderSignInApp("/", false);
  try {
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Sign in with a passkey" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("This browser cannot use a passkey");
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toBeInTheDocument();
    expect(page.loginBegin).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});
