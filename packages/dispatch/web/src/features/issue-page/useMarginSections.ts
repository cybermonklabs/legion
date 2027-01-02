import { useUserPreference } from "../../hooks/userPreference";
import type { MarginSection } from "./page-structure";

export interface MarginSections {
  readonly isOpen: (section: MarginSection) => boolean;
  readonly toggle: (section: MarginSection) => void;
}

export function useMarginSections(): MarginSections {
  const [collapsed, setCollapsed] = useUserPreference<readonly string[]>(
    "issue.margin-sections",
    (stored) => (stored === null ? [] : stored.split(",").filter((name) => name !== "")),
    (sections) => sections.join(",")
  );
  return {
    isOpen: (section) => !collapsed.includes(section),
    toggle: (section) =>
      setCollapsed(
        collapsed.includes(section)
          ? collapsed.filter((name) => name !== section)
          : [...collapsed, section]
      ),
  };
}
