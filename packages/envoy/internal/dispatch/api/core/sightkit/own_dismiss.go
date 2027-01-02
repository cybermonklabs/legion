package sightkit

import "github.com/sjawhar/envoy/internal/dispatch/store"

var OwnMessageMarkPrior = `select read_through from user_threads where login = user_threads_login($1) and thread_id = $2::uuid and ` + store.ProjectThreadPartSQL("user_threads")
