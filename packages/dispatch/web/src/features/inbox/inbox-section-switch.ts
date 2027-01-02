import type { InboxRow } from "@legion/contracts";
import type { CredentialRequests } from "../../api/credential-pending";
import type { SegmentedControlProps } from "../../components/SegmentedControl";
import { blockedOnYouCount, blockedOnYouText } from "./BlockedOnYou";
import type { useInboxAsks } from "./useInboxAsks";
import type { InboxView } from "./useInboxView";

export function inboxSectionSwitch({
  askCounts,
  credentials,
  drawn,
  ownAsks,
  view: { changeFilter, done, filter, keepingShownView, rememberedView },
  viewer,
  waitingOn,
}: Pick<ReturnType<typeof useInboxAsks>, "askCounts" | "ownAsks" | "waitingOn"> & {
  readonly credentials: CredentialRequests;
  readonly drawn: readonly InboxRow[];
  readonly view: InboxView;
  readonly viewer: string;
}): SegmentedControlProps | undefined {
  // The switch's Blocked on you: the asks waiting on the reader plus the credential requests they
  // may decide, with the oldest one's age in its accessible name and its tooltip. Choosing it
  // narrows the list to exactly those asks and leaves the credential requests above it: it takes
  // off the four fields, the assignee and the search text with the section it writes, so the
  // list holds every ask the number counts, and keeps the sort, the grouping and the view;
  // choosing All takes the section off alone. Its number is drawn only once the credential
  // requests and the sign-in have answered, and never at zero: until then, or while the
  // requests' first read has failed, the part is drawn without it, since a number that counted
  // an unread list as empty would be no number of the reader's. No switch is drawn beside an
  // agent narrowing or in the Dismissed view, where a count over the whole inbox would
  // contradict the list under it.
  const counted = blockedOnYouCount({
    asksWaiting: askCounts?.asks_waiting,
    credentials,
    list: drawn,
    ownAsks: ownAsks ?? [],
    viewer,
    waitingOn,
  });
  const blockedOnYou = filter.section === "needs-you";
  return filter.agent !== undefined || done
    ? undefined
    : {
        label: "Inbox section",
        onChange: (value) => {
          const chosen = value === "needs-you";
          if (chosen === blockedOnYou) return;
          changeFilter(
            chosen
              ? {
                  ...filter,
                  assignees: undefined,
                  filters: undefined,
                  q: undefined,
                  section: "needs-you",
                }
              : keepingShownView({
                  ...filter,
                  assignees: filter.assignees ?? rememberedView.assignees,
                  filters: filter.filters ?? rememberedView.filters,
                  section: undefined,
                }),
            !chosen &&
              ((filter.assignees === undefined && rememberedView.assignees !== undefined) ||
                (filter.filters === undefined && rememberedView.filters !== undefined))
          );
        },
        parts: [
          { label: "All", value: "all" },
          {
            count: counted?.count,
            label: "Blocked on you",
            short: "You",
            title: blockedOnYouText(counted),
            value: "needs-you",
          },
        ],
        value: blockedOnYou ? "needs-you" : "all",
      };
}
