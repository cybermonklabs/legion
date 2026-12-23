import { z } from "zod";

export const issueKey = z
  .string()
  .trim()
  .toUpperCase()
  .regex(/^[A-Z][A-Z0-9]{0,23}-[1-9][0-9]{0,11}$/);
export const defaultRoot = "VLX-5003";
export const defaultRelatedRoots = ["VLX-5011"];

export interface IssueNode {
  key: string;
  title: string;
  status: string;
  parentKey: string | null;
  children: string[];
}

export interface Tree {
  root: string;
  relatedRoots: string[];
  nodes: IssueNode[];
}

export interface SessionTie {
  sessionId: string;
  issueKey: string;
  level: "direct" | "claim" | "lead";
  source: string;
}

export interface TimeWindow {
  from: string;
  to: string;
}
