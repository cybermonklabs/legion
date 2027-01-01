import { createContext, useContext } from "react";

import type { CheckBlock } from "../../../api/types";

export interface ViewTarget {
  readonly statement: string;
  readonly key: string;
}

export interface VerificationHands {
  readonly checks?: readonly CheckBlock[];
  readonly unread?: boolean;
  readonly target?: ViewTarget;
  readonly verifyHrefOf?: (statementId: string) => string;
  readonly onVerify?: (statementId: string) => void;
}

const NO_HANDS: VerificationHands = {};

const VerificationContext = createContext<VerificationHands>(NO_HANDS);

export const VerificationProvider = VerificationContext.Provider;

export function useVerificationHands(): VerificationHands {
  return useContext(VerificationContext);
}
