import { createContext } from "react";

import type { CallChild } from "../conversation";

export interface AgentReads {
  readonly sessionId: string;
  readonly openSubagent: (child: CallChild) => void;
}

export const AgentReadsContext = createContext<AgentReads | null>(null);
