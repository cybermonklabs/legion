import { type Location, useLocation } from "react-router-dom";

export function useFollowing(): string {
  const location = useLocation();
  const continued = continuedAt(location)?.following;
  if (typeof continued === "string") return continued;
  const { hash, key, pathname, search } = location;
  return `${key} ${pathname}${search}${hash}`;
}

export interface ContinuedFollowing {
  readonly continuedFrom: {
    readonly address: string;
    readonly following: string;
    readonly expired?: boolean;
  };
}

export function continuesExpiredFollowing(location: Location): boolean {
  return continuedAt(location)?.expired === true;
}

function continuedAt(location: Location): Partial<ContinuedFollowing["continuedFrom"]> | undefined {
  const { hash, pathname, search, state } = location;
  const continued = state?.continuedFrom;
  return continued?.address === `${pathname}${search}${hash}` ? continued : undefined;
}
