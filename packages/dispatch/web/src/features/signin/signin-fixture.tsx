import { spyOn } from "bun:test";
import type { PasskeyEnrollmentOptions } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router-dom";

import {
  enrollmentOptions,
  installFakePasskeys,
  signInOptions,
} from "../../__tests__/fake-passkeys";
import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { wholeText } from "../../__tests__/whole-text";
import { ApiError, api } from "../../api/client";
import { App } from "../../app";
import "../margin/Margin";

export const invited = "invited@other.example";
export const token = "q".repeat(43);

/** Waits for the signed-in shell, whose account menu names the invited person, as app.test.tsx reads it. */
export function findSignedIn() {
  return screen.findByText(wholeText(`Signed in as ${invited}`));
}

function Address() {
  const location = useLocation();
  return (
    <output aria-label="address" data-state={JSON.stringify(location.state)}>
      {location.pathname}
      {location.hash}
    </output>
  );
}

export function renderSignInApp(
  address: string | { pathname: string; state: unknown } = "/",
  supported = true,
  begin: () => Promise<PasskeyEnrollmentOptions> = async () => enrollmentOptions(invited)
) {
  const previousAddress = window.location.href;
  const previousHistory = window.history.state;
  window.history.replaceState(null, "", typeof address === "string" ? address : address.pathname);
  const browser = supported ? installFakePasskeys() : undefined;
  const sockets = installFakeLiveSockets();
  const media = window.matchMedia;
  window.matchMedia = (() => ({
    matches: false,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
  })) as unknown as typeof window.matchMedia;
  let signedIn = false;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const spies = {
    begin: spyOn(api, "passkeyEnrollmentOptions").mockImplementation(begin),
    finish: spyOn(api, "passkeyEnroll").mockImplementation(async () => {
      signedIn = true;
      return { login: invited };
    }),
    loginBegin: spyOn(api, "passkeySignInOptions").mockResolvedValue(signInOptions),
    loginFinish: spyOn(api, "passkeySignIn").mockImplementation(async () => {
      signedIn = true;
      return { login: invited };
    }),
    who: spyOn(api, "whoAmI").mockImplementation(async () => {
      if (!signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "No session" });
      return { event_head: "0", kind: "user", login: invited, member_kind: "restricted" };
    }),
    issues: spyOn(api, "listIssues").mockResolvedValue([]),
    projects: spyOn(api, "listProjects").mockResolvedValue([]),
    state: spyOn(api, "getMyState").mockResolvedValue({}),
    inbox: spyOn(api, "getInbox").mockResolvedValue([]),
  };
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={client}>
        <App />
        <Address />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    ...spies,
    browser,
    client,
    dispose() {
      view.unmount();
      client.clear();
      for (const spy of Object.values(spies)) spy.mockRestore();
      browser?.restore();
      sockets.restore();
      window.matchMedia = media;
      window.history.replaceState(previousHistory, "", previousAddress);
    },
  };
}
