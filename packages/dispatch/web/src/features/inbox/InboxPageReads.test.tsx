import { expect, test } from "bun:test";

import { page, session } from "../../__tests__/registry-page";
import { InboxAskRowReads } from "./InboxPageReads";
import { issueAsk } from "./inbox-fixture";

// A short question row draws its asker on a phone and names no last replier at any width
// (`Inbox.tsx`'s `AskShortRow`; only the card row's chip names one), so its reads name the asker
// on a phone alone. A session named for a replier the row never draws would be a name registered
// only for hidden content, which widens the page's scoped states read past what it shows.
test("a short question row names its asker on a phone and never its last replier", async () => {
  const replied = issueAsk({
    author: { id: "s-1", kind: "session" },
    last_reply: { author: { id: "s-2", kind: "session" }, created_at: "2026-09-11T01:00:00Z" },
    waiting_on: "human",
  });
  const view = page(() => [session("s-1"), session("s-2")]);
  try {
    await view.show(<InboxAskRowReads ask={replied} phone={false} />);
    expect(view.reads, "the desktop row named a session it does not draw").toEqual([]);
    await view.show(<InboxAskRowReads ask={replied} phone />);
    expect(view.reads.map(({ sessions }) => sessions)).toEqual([["s-1"]]);
  } finally {
    view.end();
  }
});
