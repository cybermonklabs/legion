import { useState } from "react";
import { NavigationType, useLocation, useNavigationType } from "react-router-dom";

export interface FollowedHash {
  readonly hash: string;
}

export function useFollowedHash(): FollowedHash {
  const { hash, key, pathname, search } = useLocation();
  const pressed = useNavigationType() !== NavigationType.Pop;
  const address = `${pathname}${search}${hash}`;
  const [last, setLast] = useState({ address, followed: { hash }, key });
  if (last.key === key && last.address === address) return last.followed;
  const pressedAgain = pressed && last.address === address;
  const followed = pressedAgain || last.followed.hash !== hash ? { hash } : last.followed;
  setLast({ address, followed, key });
  return followed;
}
