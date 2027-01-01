export interface SplitButtonItem {
  id: string;
  label: string;
  hotkey: string;
  refused?: string;
  run: () => void;
}
