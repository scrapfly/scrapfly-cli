package main

import (
	"strings"
	"testing"
)

func TestScrapeCountryListsReachAPI(t *testing.T) {
	for _, country := range []string{"us", "BR,pt,es", "-us,-ca", "us:1,ca:2", "us,-ca"} {
		t.Run(country, func(t *testing.T) {
			flags, served := scrapeAPI(t)
			cmd := newScrapeCmd(flags)
			cmd.SetArgs([]string{"https://web-scraping.dev", "--country", country})
			var err error
			_, _ = captureStdio(t, func() { err = cmd.Execute() })
			if err != nil {
				t.Fatal(err)
			}
			requests := served()
			if len(requests) != 1 {
				t.Fatalf("requests=%d", len(requests))
			}
			if got := requests[0].URL.Query().Get("country"); got != strings.ToLower(country) {
				t.Errorf("country = %q, want %q", got, strings.ToLower(country))
			}
		})
	}
}

func TestScrapeInvalidCountryDoesNotReachAPI(t *testing.T) {
	for _, country := range []string{"us,", "us,,ca", "us:0", "us:128", "-"} {
		t.Run(country, func(t *testing.T) {
			flags, served := scrapeAPI(t)
			cmd := newScrapeCmd(flags)
			cmd.SetArgs([]string{"https://web-scraping.dev", "--country", country})
			var err error
			_, _ = captureStdio(t, func() { err = cmd.Execute() })
			if err == nil {
				t.Fatal("invalid country accepted")
			}
			if requests := served(); len(requests) != 0 {
				t.Fatalf("invalid country sent %d requests", len(requests))
			}
		})
	}
}
