package access

//lockwaits:exempt ["members.go", "SetMemberKind", "select member_kind from people where email = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["store.go", "OwnerAllowed", "select member_kind from people where email = $1 for share", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["store.go", "TieSession", "with locked as ( select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text)) )", "a lock inside a larger statement, ahead of the write or the read it guards"]
