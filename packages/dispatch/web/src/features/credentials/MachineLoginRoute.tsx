import { useQuery } from "@tanstack/react-query";
import { lazy, type ReactNode } from "react";

import { NotFoundPage } from "../shell/NotFoundPage";
import { credentialCapabilitiesQuery } from "./logic/capabilities";

const MachineLoginPage = lazy(() =>
  import("./MachineLoginPage").then((module) => ({ default: module.MachineLoginPage }))
);

export function MachineLoginRoute(): ReactNode {
  const capabilities = useQuery(credentialCapabilitiesQuery());
  if (capabilities.isPending) {
    return null;
  }
  return capabilities.data?.machine_code_page === true ? <MachineLoginPage /> : <NotFoundPage />;
}
