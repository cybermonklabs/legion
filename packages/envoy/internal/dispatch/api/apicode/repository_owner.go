package apicode

import "net/http"

// RepositoryOwnerPrivate refuses clearing or transferring a private project's repository.
var RepositoryOwnerPrivate = v2Only("REPOSITORY_OWNER_PRIVATE", http.StatusConflict)

// RepositoryOwnershipInputInvalid is a missing project member or a value that is neither a project key nor null.
var RepositoryOwnershipInputInvalid = Condition{"repository ownership input invalid"}

// RepositoryOwnerStillPrivate is an ownership write that would move a repository away from a private project.
var RepositoryOwnerStillPrivate = Condition{"repository owner still private"}

// RepositoryMissing is a repository outside the caller's viewer.
var RepositoryMissing = Condition{"repository missing"}
