package main

import "testing"

func TestListsOnlyAddedWaitsAndBounds(t *testing.T) {
	src := []byte("package p\nimport \"time\"\nfunc f(){\n time.Sleep(time.Second)\n <-time.After(2*time.Second)\n conn.Flush()\n testwait.Eventually(t, f)\n ctx,cancel:=context.WithTimeout(ctx,3*time.Second)\n fake.Set(fake.Now().Add(time.Hour))\n}\n")
	got, err := clocks("x_test.go", src, map[int]bool{4: true, 5: true, 6: true, 7: true, 8: true, 9: true})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, g := range got {
		kinds[g.Kind]++
	}
	if kinds["time.Sleep"] != 1 || kinds["time.After"] != 1 || kinds["Flush"] != 1 || kinds["testwait.Eventually"] != 1 || kinds["fixed-timeout"] != 1 || len(got) != 5 {
		t.Fatalf("clocks = %#v", got)
	}
}
