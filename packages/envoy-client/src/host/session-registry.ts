import type { EnvoyClient, Interest, SetRoleInput, SubscribeResult } from "../transport";

export type RegistrationAnswer = Interest & Partial<Omit<SubscribeResult, keyof Interest>>;

export type RoleClaimAnswer =
  | {
      readonly claimed: true;
      readonly interest?: Interest;
      readonly holderEpoch?: number;
      readonly warnings: readonly string[];
    }
  | { readonly claimed: false; readonly holder: string };

export interface SessionRegistry
  extends Pick<EnvoyClient, "unsubscribe" | "getInterest" | "getRole" | "unregisterSession"> {
  readonly setRole: (input: SetRoleInput) => Promise<RoleClaimAnswer>;
  readonly claimUnderWay?: (role: string) => string | undefined;
  readonly tellGrant?: (role: string, text: string) => void;
  readonly giveUpClaim?: (role: string) => void;
}
