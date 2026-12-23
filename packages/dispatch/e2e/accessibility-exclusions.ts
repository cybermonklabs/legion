export interface AccessibilityExclusion {
  readonly rule: string;
  readonly route: string;
  readonly selector: string;
  readonly reason: string;
  readonly owner: string;
}

export const accessibilityExclusions: readonly AccessibilityExclusion[] = [];
