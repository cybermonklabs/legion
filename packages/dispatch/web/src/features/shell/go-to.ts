import { useLocation, useNavigate } from "react-router-dom";

import { endPressOnLeaving } from "../../components/focus-place";

export function useGoTo(): (path: string) => void {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  return (path) => {
    if (path !== pathname) endPressOnLeaving();
    navigate(path);
  };
}
