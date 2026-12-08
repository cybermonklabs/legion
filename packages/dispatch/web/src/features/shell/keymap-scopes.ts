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
  }
}
