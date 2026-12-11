package lightcurvefiller

import (
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
)

type HeaderTransport struct {
	Base            http.RoundTripper
	TLSClientConfig *tls.Config
	Headers         map[string]string
}

func (t *HeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Clone request to avoid mutating shared state
	req = req.Clone(req.Context())

	for k, v := range t.Headers {
		if req.Header.Get(k) == "" {
			req.Header.Set(k, v)
		}
	}

	return t.base().RoundTrip(req)
}

func (t *HeaderTransport) base() http.RoundTripper {
	if t.Base != nil {
		return t.Base
	}
	if t.TLSClientConfig != nil {
		return &http.Transport{TLSClientConfig: t.TLSClientConfig}
	}
	return http.DefaultTransport
}

// NewClient creates an HTTP client for one API's credentials.
func NewClient(bearer string, useBearer, allowSelfSigned bool) *http.Client {
	transport := HeaderTransport{
		Headers: map[string]string{
			"Content-Type": "application/json",
		},
	}

	if useBearer {
		transport.Headers["Authorization"] = fmt.Sprintf("Bearer %s", bearer)
		log.Printf("Added bearer authorization header")
	}

	if allowSelfSigned {
		base := http.DefaultTransport.(*http.Transport).Clone()
		base.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true,
		}
		transport.Base = base
		log.Printf("Added TLSClientConfig required for self-signed certificates")
	}

	return &http.Client{
		Transport: &transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			origin := via[0].URL
			if len(via) >= 10 || req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

func (c LightServeConfiguration) GetClient() *http.Client {
	return c.soauth.Client(c.bearer, c.use_bearer, c.allow_self_signed)
}

func (c ReaderConfiguration) GetClient() *http.Client {
	return c.soauth.Client(c.bearer, c.use_bearer, c.allow_self_signed)
}
