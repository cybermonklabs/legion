import { useLocation, useNavigate } from "react-router-dom";

import { useFollowing } from "./slots/following";

/**
 * How the filter by words writes `?q=`, the words it holds (part N's R4): in place, keeping the
 * rest of the address, by a replace marked with the following the words were typed in
 * (`slots/following.ts`), so the stage never swaps a view for the outline while the reader types
 * (decision 368). No words take `?q=` out.
 */
export function useWriteWords(): (words: string) => void {
  const navigate = useNavigate();
  const { hash, pathname, search } = useLocation();
  const following = useFollowing();
  return (words) => {
    const query = new URLSearchParams(search);
    if (words === "") query.delete("q");
    else query.set("q", words);
    const rest = query.toString();
    const to = `${pathname}${rest === "" ? "" : `?${rest}`}${hash}`;
    navigate(to, { replace: true, state: { words: following } });
  };
}
