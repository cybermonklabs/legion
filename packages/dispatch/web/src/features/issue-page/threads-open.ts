import { useLocation } from "react-router-dom";

import { parseIssuePath } from "../refs/page-routes";

export function useThreadsOpen(): boolean {
  const { pathname, search } = useLocation();
  return parseIssuePath(pathname, search)?.kind === "threads";
}
