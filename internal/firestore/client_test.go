package firestore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEditionID(t *testing.T) {
	dublin, err := time.LoadLocation("Europe/Dublin")
	if err != nil {
		t.Fatal(err)
	}
	am := time.Date(2026, 12, 20, 8, 0, 0, 0, dublin)
	if got := EditionID(am, dublin); got != "2026-12-20-am" {
		t.Errorf("AM editionID = %q, want 2026-12-20-am", got)
	}
	noon := time.Date(2026, 12, 20, 13, 0, 0, 0, dublin)
	if got := EditionID(noon, dublin); got != "2026-12-20-noon" {
		t.Errorf("Noon editionID = %q, want 2026-12-20-noon", got)
	}
	pm := time.Date(2026, 12, 20, 20, 0, 0, 0, dublin)
	if got := EditionID(pm, dublin); got != "2026-12-20-pm" {
		t.Errorf("PM editionID = %q, want 2026-12-20-pm", got)
	}
}

func TestGetEditionDecodesDocumentAndHandles404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
		}
		if r.URL.Path == "/projects/renbaitter/databases/ireland-news/documents/editions/missing" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"fields":{
			"editionId":{"stringValue":"2026-12-20-am"},
			"status":{"stringValue":"ready"},
			"model":{"stringValue":"gemini-helium"},
			"items":{"arrayValue":{"values":[{"mapValue":{"fields":{
				"id":{"stringValue":"1"},
				"priority":{"integerValue":"1"},
				"category":{"stringValue":"weather_warning"},
				"source":{"stringValue":"Met Éireann"},
				"url":{"stringValue":"https://met.ie/warnings"},
				"urlVerified":{"booleanValue":true},
				"headline":{"stringValue":"強風警報"},
				"lead":{"stringValue":"西部に黄色の強風警報。"},
				"detail":{"stringValue":"外出時は注意してください。"}
			}}}]}}
		}}`)
	}))
	defer srv.Close()

	c := NewClient("renbaitter", "ireland-news", WithEndpoint(srv.URL), WithStaticToken("tok"))

	ed, err := c.GetEdition(context.Background(), "2026-12-20-am")
	if err != nil {
		t.Fatal(err)
	}
	if ed.EditionID != "2026-12-20-am" || len(ed.Items) != 1 || !ed.Items[0].URLVerified {
		t.Fatalf("unexpected edition: %+v", ed)
	}

	if _, err := c.GetEdition(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}
