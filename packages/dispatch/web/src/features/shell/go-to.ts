import { useLocation, useNavigate } from "react-router-dom";

import { endPressOnLeaving } from "../../components/focus-place";

/**
 * Goes to a page, as a "Go to" key does: a move to another page first ends the press that the page
 * being left holds.
 */
export function useGoTo(): (path: string) => void {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  return (path) => {
    if (path !== pathname) endPressOnLeaving();
    navigate(path);
  };
}
