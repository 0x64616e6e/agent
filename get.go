package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// getLimit is the longest a download may take.
const getLimit = 15 * time.Minute

// getTransport is a variable so that tests can trust their own server.
var getTransport http.RoundTripper = http.DefaultTransport

// get copies what's at url to w. The update command uses it because webfs
// encrypts but doesn't check who answers, and what it fetches gets installed.
// Redirects are followed, but only to https.
func get(url string, w io.Writer) error {
	c := &http.Client{
		Timeout:   getLimit,
		Transport: getTransport,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.URL.Scheme != "https" {
				return errors.New("sent on to an address that isn't https")
			}
			if len(via) > 5 {
				return errors.New("sent on too many times")
			}
			return nil
		},
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}
	if req.URL.Scheme != "https" {
		return errors.New("only https addresses")
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	n, err := io.Copy(w, resp.Body)
	if err == nil && resp.ContentLength >= 0 && n != resp.ContentLength {
		err = io.ErrUnexpectedEOF
	}
	return err
}
