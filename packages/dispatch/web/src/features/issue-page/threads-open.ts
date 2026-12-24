import { useLocation } from "react-router-dom";

import { parseIssuePath } from "../refs/page-routes";
import { issueAddress } from "./issue-address";

export function useThreadsOpen(): boolean {
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  return route !== undefined && issueAddress(route, search, hash, undefined).preset === "threads";
}
