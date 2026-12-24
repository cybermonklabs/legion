import { createContext, type ReactNode, useContext } from "react";

export type ReferenceHost = "record" | "control" | "plain" | "diff";

const ReferenceHostContext = createContext<ReferenceHost>("record");

export function useReferenceHost(): ReferenceHost {
  return useContext(ReferenceHostContext);
}

export function hostLinksReferences(host: ReferenceHost): boolean {
  return host === "record";
}

export function hostDrawsMarkup(host: ReferenceHost): boolean {
  return host === "record" || host === "control";
}

export function ReferenceHostIs({
  children,
  host,
}: {
  children: ReactNode;
  host: ReferenceHost;
}): ReactNode {
  return <ReferenceHostContext.Provider value={host}>{children}</ReferenceHostContext.Provider>;
}
