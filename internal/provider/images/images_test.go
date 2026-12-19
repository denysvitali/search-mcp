package images

import "testing"

func TestCommonsRankingAndFileTypes(t *testing.T) {
	rows, err := commons([]byte(`{"query":{"pages":[
{"index":3,"imageinfo":[{"url":"https://img.test/3","mime":"image/jpeg"}]},
{"index":1,"title":"File:Cat","imageinfo":[{"url":"https://img.test/1","mime":"image/png","thumburl":"https://img.test/thumb","descriptionurl":"https://example.org/cat"}]},
{"index":2,"imageinfo":[{"url":"https://img.test/2","mime":"video/webm"}]}]}}`))
	if err != nil || len(rows) != 2 || rows[0].Title != "Cat" || rows[0].Thumbnail != "https://img.test/thumb" || rows[0].PageURL != "https://example.org/cat" {
		t.Fatalf("%+v %v", rows, err)
	}
	if _, err := commons([]byte(`{"error":{"code":"badvalue"}}`)); err == nil {
		t.Fatal("accepted an API error")
	}
	if rows, err := commons([]byte(`{"batchcomplete":true}`)); err != nil || len(rows) != 0 {
		t.Fatal("expected valid empty search")
	}
}
func TestOpenverseLinks(t *testing.T) {
	rows, err := openverse([]byte(`{"results":[{"url":"file:///tmp/a"},{"url":"https://img.test/b","foreign_landing_url":"https://example.org/b","thumbnail":"javascript:bad","creator":"Alice","license":"by","license_version":"4.0"}]}`))
	if err != nil || len(rows) != 1 || rows[0].Thumbnail != "" || rows[0].PageURL != "https://example.org/b" || rows[0].Description != "Alice by 4.0" {
		t.Fatalf("%+v %v", rows, err)
	}
	if _, err := openverse([]byte(`{"detail":"bad query"}`)); err == nil {
		t.Fatal("accepted an API error")
	}
}
