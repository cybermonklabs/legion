import { useState } from "react";
import { useLocation } from "react-router-dom";

export interface FollowedHash {
  readonly hash: string;
}

export function useFollowedHash(): FollowedHash {
  const { hash, key, pathname, search } = useLocation();
  const address = `${pathname}${search}${hash}`;
  const [last, setLast] = useState({ address, followed: { hash }, key });
  if (last.key === key && last.address === address) return last.followed;
  const followed =
    last.address === address || last.followed.hash !== hash ? { hash } : last.followed;
  setLast({ address, followed, key });
  return followed;
}
