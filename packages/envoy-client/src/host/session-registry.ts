import type { Interest, RoleInfo, SetRoleInput } from "../transport";

export type RegistrationAnswer = Interest & { readonly subagentDirect?: true };

export type RoleClaimAnswer =
  | {
      readonly claimed: true;
      readonly interest?: Interest;
      readonly warnings: readonly string[];
    }
  | { readonly claimed: false; readonly holder: string };

export interface UnsubscribeInput {
  readonly sessionID: string;
  readonly topics: readonly string[];
}

export interface SessionRegistry {
  readonly unsubscribe: (input: UnsubscribeInput) => Promise<void>;
  readonly getInterest: (sessionID: string) => Promise<Interest>;
  readonly getRole: (role: string) => Promise<RoleInfo>;
  readonly setRole: (input: SetRoleInput) => Promise<RoleClaimAnswer>;
  readonly claimUnderWay?: (role: string) => string | undefined;
  readonly tellGrant?: (role: string, text: string) => void;
  readonly giveUpClaim?: (role: string) => void;
}
