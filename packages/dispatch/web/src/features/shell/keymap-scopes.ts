import "@legion/design/shell/keymap";

declare module "@legion/design/shell/keymap" {
  interface KeymapScopes {
    inbox: true;
    project: true;
    architecture: true;
    board: true;
    delivery: true;
    issue: true;
    document: true;
    agents: true;
    "agent-live": true;
    answers: true;
    /** The ask card's own keys: pushed above the page's scope while a card, or the Inbox row
     *  whose card the reading pane shows, is in hand, so `1`–`9`, Enter and the card's letters
     *  act on the card before the page's keys do (`features/inbox/ask-card-keys.ts`). */
    ask: true;
  }
}
