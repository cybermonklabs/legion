import type { ReactNode } from "react";

export interface NodeProps {
  badge: ReactNode;
}

export interface GoodProps {
  label: string;
  count: number;
  onPress: () => void;
  children?: ReactNode;
}
