import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event cannot submit twice in one turn before React renders the pending state.
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { answerRequests } from "../../__tests__/network";
import { PasskeyLinkForm } from "./PasskeyLinkForm";

const path = "/api/v2/people/:email";
const link = "https://dispatch.example/enroll#once-only-secret";
const expires = "2026-12-18T12:00:00Z";

function form() {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <PasskeyLinkForm />
    </QueryClientProvider>
  );
  return { client, ...view };
}

function cachedAnswers(client: QueryClient): string {
  return JSON.stringify(
    client
      .getMutationCache()
      .getAll()
      .map((entry) => entry.state)
  );
}

async function fillEmail() {
  const user = userEvent.setup();
  const email = screen.getByRole("textbox", { name: "Invited email" });
  await user.type(email, "New@other.example");
  return { user, email, button: screen.getByRole("button", { name: "Create Passkey Link" }) };
}

function mintAnswer() {
  return Response.json(
    {
      email: "new@other.example",
      logins_ended: false,
      passkey_link: { link, expires_at: expires },
    },
    { status: 200 }
  );
}

test("sends the invited address once, then shows the link and discards it on close", async () => {
  const answer = Promise.withResolvers<Response>();
  const requests: { address: unknown; key: string | null }[] = [];
  answerRequests(
    http.patch(path, ({ params, request }) => {
      requests.push({ address: params.email, key: request.headers.get("Idempotency-Key") });
      return answer.promise;
    })
  );
  const { client, unmount } = form();
  try {
    const { email, user } = await fillEmail();
    const element = email.closest("form");
    if (!element) throw new Error("invitation has no form");
    act(() => {
      fireEvent.submit(element);
      fireEvent.submit(element);
    });
    await waitFor(() =>
      expect(requests).toEqual([{ address: "new@other.example", key: expect.any(String) }])
    );
    answer.resolve(mintAnswer());
    await screen.findByText(link);
    expect(screen.getByRole("button", { name: "Copy" })).toBeInTheDocument();
    expect(screen.getByText(new Date(expires).toLocaleString())).toHaveAttribute(
      "datetime",
      expires
    );
    await user.click(screen.getByRole("button", { name: "Close" }));
    expect(screen.queryByText(link)).not.toBeInTheDocument();
    expect(cachedAnswers(client)).not.toContain(link);
  } finally {
    unmount();
    client.clear();
  }
});

test("a held mint shows its refusal and no link", async () => {
  answerRequests(
    http.patch(path, () =>
      Response.json(
        {
          code: "RESTRICTED_MEMBER_UNAVAILABLE",
          error: "restricted member enrollment is not yet available in this release",
        },
        { status: 409 }
      )
    )
  );
  const { client, unmount } = form();
  try {
    const { user, button } = await fillEmail();
    await user.click(button);
    expect(await screen.findByRole("alert")).toHaveTextContent(/\S/);
    expect(button).not.toHaveAttribute("aria-disabled", "true");
    expect(cachedAnswers(client)).not.toContain(link);
    expect(screen.queryByRole("button", { name: "Copy" })).not.toBeInTheDocument();
  } finally {
    unmount();
    client.clear();
  }
});

test("leaving while a mint is pending discards its later credential answer", async () => {
  const started = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<Response>();
  answerRequests(
    http.patch(path, () => {
      started.resolve();
      return answer.promise;
    })
  );
  const { client, unmount } = form();
  try {
    const { user, button } = await fillEmail();
    await user.click(button);
    await started.promise;
    const mutation = client.getMutationCache().findAll({ mutationKey: ["member-passkey-link"] })[0];
    expect(mutation).toBeDefined();
    unmount();
    await act(async () => answer.resolve(mintAnswer()));
    await waitFor(() => expect(mutation?.state.status).toBe("success"));
    expect(cachedAnswers(client)).not.toContain(link);
  } finally {
    unmount();
    client.clear();
  }
});
