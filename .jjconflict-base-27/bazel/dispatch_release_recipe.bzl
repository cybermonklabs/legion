"""Load at call sites, so a change to one release mode does not change shared rule hashes."""

load("@dispatch_release_recipes//:recipes.bzl", "USES_SOURCE")

def dispatch_release_recipe(repository):
    """Return the preparation input, or None for a published archive."""
    if USES_SOURCE[repository]:
        return Label("//packages/envoy/scripts:dispatch_release_recipe")
    return None
