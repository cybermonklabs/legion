package apicode

// TokenScopeNotHeld is a personal token's scopes, at its mint or at a change of them, naming a
// scope other than read that the caller's own credential does not hold, a scope the token holds
// already included (POST /api/v2/tokens and PATCH /api/v2/tokens/{id}, and the same two below
// /api/v2/me/agent-tokens), answered OAUTH_SCOPE_REQUIRED.
var TokenScopeNotHeld = Condition{"token scope not held by the caller"}
