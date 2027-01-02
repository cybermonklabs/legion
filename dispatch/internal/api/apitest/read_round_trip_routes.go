//go:build testhooks

package apitest

var RoutedListTargets = []string{"/api/v1/inbox?project=TEST", "/api/v2/asks?project=TEST&state=open&include=thread"}
