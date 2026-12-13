// SPDX-License-Identifier: AGPL-3.0-only
package service

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"time"
)

// Only the Hue API transport uses this trust model. Older bridge certificates
// contain a CN but no SAN, so authenticate the exact DER leaf instead.
func configureHueTLS(t *http.Transport) {
	pin := os.Getenv("HUE_CERT_SHA256")
	if pin == "" {
		return
	}
	t.Proxy = nil
	t.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		InsecureSkipVerify: true, // replaced by mandatory leaf pin and validity checks
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("missing Hue certificate")
			}
			leaf := cs.PeerCertificates[0]
			sum := sha256.Sum256(leaf.Raw)
			now := time.Now()
			if hex.EncodeToString(sum[:]) != pin || now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
				return errors.New("unexpected or expired Hue certificate")
			}
			return nil
		},
	}
}
