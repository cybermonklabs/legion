import { useEffect, useState } from "react";

export function useRunsFold(arrival: string | undefined, replaced: boolean) {
  const [openedBy, setOpenedBy] = useState<"address" | "reader" | null>(
    arrival === undefined ? null : "address"
  );
  useEffect(() => {
    if (arrival !== undefined) setOpenedBy((source) => source ?? "address");
    else if (replaced) setOpenedBy((source) => (source === "address" ? null : source));
  }, [arrival, replaced]);
  const expanded = openedBy !== null && !(openedBy === "address" && replaced);
  const press = () => setOpenedBy(expanded ? null : arrival === undefined ? "reader" : "address");
  return { expanded, openedBy, press };
}
