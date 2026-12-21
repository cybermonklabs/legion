import { createContext } from "react";

import type { CallChild } from "../conversation";

/**
 * What a part reads beyond its message: the session the view shows, whose history requests bring
 * an image's bytes, and how a subagent's row opens that subagent's own page in the view's main
 * column, which the page above the thread holds, since a row of the activity pane opens it too.
 */
export interface AgentReads {
  readonly sessionId: string;
  readonly openSubagent: (child: CallChild) => void;
}

export const AgentReadsContext = createContext<AgentReads | null>(null);
