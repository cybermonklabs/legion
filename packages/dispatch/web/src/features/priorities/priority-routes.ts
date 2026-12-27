export const PRIORITIES_PATH = "/priorities";

export const priorityPath = (id: string): string => `${PRIORITIES_PATH}/${encodeURIComponent(id)}`;
