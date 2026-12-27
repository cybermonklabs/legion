import { type Location, useLocation } from "react-router-dom";

export function useFollowing(): string {
  const location = useLocation();
  const continued = continuedAt(location)?.following;
  if (typeof continued === "string") return continued;
  const { hash, key, pathname, search } = location;
  return `${key} ${pathname}${search}${hash}`;
}

const actsFollowings = new WeakMap<AbortController, string>();

export function noteActsFollowing(acts: AbortController, following: string): void {
  actsFollowings.set(acts, following);
}

export function actsFollowing(acts: AbortController | undefined): string | undefined {
  return acts === undefined ? undefined : actsFollowings.get(acts);
}

export interface ContinuedFollowing {
  readonly continuedFrom: {
    readonly address: string;
    readonly following: string;
    readonly expired?: boolean;
  };
}

export function continuesFollowing(location: Location, following: string | undefined): boolean {
  return following !== undefined && continuedAt(location)?.following === following;
}

export function continuesExpiredFollowing(location: Location): boolean {
  return continuedAt(location)?.expired === true;
}

function continuedAt(location: Location): Partial<ContinuedFollowing["continuedFrom"]> | undefined {
  const { hash, pathname, search, state } = location;
  const continued = state?.continuedFrom;
  return continued?.address === `${pathname}${search}${hash}` ? continued : undefined;
}
