import { useEffect, useRef } from "react";

/** Whether the component that calls this is still on the page: false until its effects first run,
 *  then true until its cleanup. Work that goes on past the component - a write still out, a hold
 *  that answers later - reads it as it settles, to tell whether the component is left to act on
 *  what it answered. */
export function useMountedRef(): { readonly current: boolean } {
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  return mounted;
}
