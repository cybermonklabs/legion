import {
  type Selection,
  SelectionError,
  selectionFrom,
  selectionParameters,
  selectionParams,
} from "../../shared/contract";
import type { ActivityRead, SurfaceQueryParameter } from "./surface";

export interface Address {
  pathname: string;
  search: string;
  selection: Selection | null;
  queryParameters: URLSearchParams;
  error: string | null;
}

const sharedNames = new Set<string>(selectionParameters.map(({ name }) => name));

export function pageHref(path: string, address: Address, samePage: boolean): string {
  if (address.selection === null) return path;
  const search = samePage ? address.search : `?${selectionParams(address.selection)}`;
  return `${path}${search}`;
}

/** The address of an Activity read: its path, with the selection and its other parameters. */
export function activityAddress({ path, selection, query }: ActivityRead): string {
  const params = selectionParams(selection);
  for (const [key, value] of Object.entries(query)) params.set(key, value);
  return `${path}?${params}`;
}

export function surfaceParameters(
  search: URLSearchParams,
  fields: readonly SurfaceQueryParameter[]
): URLSearchParams {
  const result = new URLSearchParams();
  for (const { name } of fields) {
    for (const value of search.getAll(name)) result.append(name, value);
  }
  return result;
}

export function readAddress(
  pathname: string,
  search: string,
  fields: readonly SurfaceQueryParameter[] = []
): Address {
  const params = new URLSearchParams(search);
  const queryParameters = surfaceParameters(params, fields);
  try {
    for (const { name } of fields) {
      if (sharedNames.has(name))
        throw new SelectionError("Page parameters cannot replace the shared selection.", name);
    }
    return {
      pathname,
      search,
      selection: selectionFrom(params, fields),
      queryParameters,
      error: null,
    };
  } catch (error) {
    return { pathname, search, selection: null, queryParameters, error: (error as Error).message };
  }
}

export function replaceParameters(
  search: string,
  keys: readonly string[],
  values: URLSearchParams,
  reset: readonly string[] = []
): URLSearchParams {
  const params = new URLSearchParams(search);
  for (const key of keys) params.delete(key);
  for (const [key, value] of values) {
    if (!keys.includes(key))
      throw new SelectionError("Remove the unsupported query parameter.", key);
    params.append(key, value);
  }
  for (const key of reset) params.delete(key);
  return params;
}
