import { expect, spyOn } from "bun:test";
import type { Agent, AskFollower, Subscriber } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { AskRecipients, type AskRecipientsProps } from "./AskRecipients";

export const followers: AskFollower[] = [
  { session_id: "0123456789abcdef", since: "2026-09-14T10:00:00Z" },
  { session_id: "fedcba9876543210", since: "2026-09-14T10:05:00Z" },
];

export function subscriber(
  sessionId: string,
  title: string,
  extra: Partial<Subscriber> = {}
): Subscriber {
  return {
    last_seen: Date.now(),
    live: true,
    removable: true,
    session_id: sessionId,
    title,
    topics: ["notifications.dispatch.issue.CORE-1.>"],
    ...extra,
  };
}

export async function renderRecipients({
  agents = [],
  client: queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  }),
  incomplete = false,
  props = {},
  removeFollower = async () => {},
  subscribers = [],
}: {
  agents?: Agent[] | Error;
  client?: QueryClient;
  incomplete?: boolean;
  props?: Partial<AskRecipientsProps>;
  removeFollower?: AskRecipientsProps["removeFollower"];
  subscribers?: Subscriber[] | Error;
} = {}) {
  const listAgentStates = spyOn(api, "listAgentStates");
  if (agents instanceof Error) {
    listAgentStates.mockRejectedValue(agents);
  } else {
    listAgentStates.mockImplementation(statesOf(agents));
  }
  const getIssueSubscribers = spyOn(api, "getIssueSubscribers");
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers");
  if (subscribers instanceof Error) {
    getIssueSubscribers.mockRejectedValue(subscribers);
    getArtifactSubscribers.mockRejectedValue(subscribers);
  } else {
    getIssueSubscribers.mockResolvedValue({ incomplete, rows: subscribers });
    getArtifactSubscribers.mockResolvedValue({ incomplete, rows: subscribers });
  }
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const recipients = (drawn: Partial<AskRecipientsProps>) => {
    const card = (
      <AskRecipients
        askId="ask-1"
        claimant={null}
        followers={followers}
        owner={{ artifact_id: null, issue_key: "CORE-1" }}
        removeFollower={removeFollower}
        route={null}
        routeHolder={null}
        routeStatus={null}
        routeStatusReason={null}
        {...drawn}
      />
    );
    return (
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>{card}</QueryClientProvider>
      </MemoryRouter>
    );
  };
  let view = render(recipients(props));
  const user = userEvent.setup();
  await afterFrameAndTasks();
  await waitFor(() => expect(queryClient.isFetching({ queryKey: ["subscribers"] })).toBe(0));
  return {
    getArtifactSubscribers,
    getIssueSubscribers,
    queryClient,
    rerender: (next: Partial<AskRecipientsProps>) =>
      view.rerender(recipients({ ...props, ...next })),
    reopen: () => {
      view.unmount();
      view = render(recipients(props));
    },
    unmount: () => {
      view.unmount();
      listAgentStates.mockRestore();
      getIssueSubscribers.mockRestore();
      getArtifactSubscribers.mockRestore();
    },
    user,
  };
}
