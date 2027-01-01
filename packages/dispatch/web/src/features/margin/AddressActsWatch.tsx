import { type ReactNode, type RefObject, useLayoutEffect } from "react";

import { abortOnReaderAct } from "../../components/reader-acts";

export function AddressActsWatch({
  actsRef,
}: {
  actsRef: RefObject<AbortController | undefined>;
}): ReactNode {
  useLayoutEffect(() => {
    const acts = abortOnReaderAct();
    actsRef.current = acts;
    return () => acts.abort();
  }, [actsRef]);
  return null;
}
