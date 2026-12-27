package users

import "golang.org/x/crypto/bcrypt"

// fakeHash is the hash of a random password that nobody knows. Login checks it when the email
// has no account, so the answer takes the same time and does not show who has one.
const fakeHash = "$2a$10$KVeYOnPMaCF.Nf2SwJfzGuAkRRPLAnFaMCg5pmq1B8ZRTu7JW37GK"

func HashPass(plainPass string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(plainPass), bcrypt.DefaultCost)
}

func VerifyPassword(hashedPass, plainPass string) bool {
	err := bcrypt.CompareHashAndPassword([]byte(hashedPass), []byte(plainPass))
	return err == nil
}
