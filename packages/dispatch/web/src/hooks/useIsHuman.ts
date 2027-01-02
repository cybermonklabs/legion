import type { AuthenticatedUser } from "@legion/contracts";
import { type QueryStatus, useQuery } from "@tanstack/react-query";
import { whoAmIQuery } from "../api/queries";

type FocusRule = (query: { readonly state: { readonly status: QueryStatus } }) => "always" | false;
export type EventFreshness = Readonly<{ refetchOnWindowFocus: FocusRule; staleTime: number }>;

export function isHuman(principal: Pick<AuthenticatedUser, "kind"> | undefined): boolean {
  return principal?.kind === "user";
}

export function useIsHuman({
  freshness,
  subscribed = true,
}: {
  readonly freshness?: EventFreshness;
  readonly subscribed?: boolean;
} = {}): boolean {
  return isHuman(useQuery({ ...whoAmIQuery(), ...freshness, subscribed }).data);
}
