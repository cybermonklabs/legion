package apicode

// FreeNameRefused is an upload whose free_name is neither true nor false, or is true beside a
// precondition, which names what an upload replaces (POST /api/v2/artifacts), answered INVALID_QUERY
// before anything is stored.
var FreeNameRefused = Condition{"free name refused"}
